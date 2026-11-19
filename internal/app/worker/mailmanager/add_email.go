package mailmanager

import (
	"context"
	"errors"

	"github.com/warmbly/warmbly/internal/app/worker/wmail"
	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/repository"
)

// errBrokerUnavailable: a managed mailbox needs the backend's token broker.
var errBrokerUnavailable = errors.New("cloud-managed mailbox needs ENCRYPTED_KEYS_BACKEND_URL and ENCRYPTED_KEYS_WORKER_TOKEN for brokered tokens")

var errComposioBrokerUnavailable = errors.New("Composio warmup mailbox needs the internal mail broker")

func (m *MailManager) AddWMail(
	ctx context.Context,
	data *models.AddWorkerEmail,
) error {
	dataCopy := *data
	data = &dataCopy
	old := m.Get(data.ID)
	if old != nil {
		if old.SameExecution(data) {
			old.ApplySyncPolicy(data.Sync)
			return nil
		}
		old.Stop()
		old.Drain()
		old.ResumeInto(data)
	}
	// Cfg is avro-excluded from the payload, so rebuild it from the worker's
	// local oauth config for token refresh (no-op for smtp_imap).
	data.Cfg = m.cfgFor(data.Type)
	if data.Composio != nil && m.composioMail == nil {
		return errComposioBrokerUnavailable
	}
	if data.Brokered && data.Composio == nil {
		if m.tokenBroker == nil {
			return errBrokerUnavailable
		}
		data.TokenSource = m.tokenBroker.Source(data.ID)
		if b, ok := m.tokenBroker.(repository.BrokeredIMAPTokenClient); ok && data.Type == models.InboxProviderGoogle {
			data.IMAPTokenSource = b.IMAPSource(data.ID)
		}
	}

	var newMail *wmail.WMail
	newMail, err := wmail.NewWMail(
		data,
		m.OnEvent,
		func() {
			m.TerminateMailbox(data.ID, newMail)
		},
		m.cache,
		m.storage,
		m.emailMessageMapRepository,
		m.syncContextRepository,
		m.cipherService,
	)
	if err != nil {
		// Surface it: swallowing this leaves the mailbox absent from the map
		// while the caller logs a successful load, so a mailbox that cannot
		// authenticate looks connected and silently never sends or syncs.
		return err
	}
	if newMail.ComposioData != nil {
		newMail.ComposioData.Client = m.composioMail
	}

	// Built before the lock: NewWMail dials the server, and holding the lock
	// through that stalled every send and lookup on this worker.
	m.Lock()
	if current := m.Emails[data.ID]; current != old {
		m.Unlock()
		newMail.Discard()
		return nil
	}
	newMail.PreservePending(old)
	m.Emails[data.ID] = newMail
	newMail.ExecutorID = m.ExecutorID
	m.Unlock()

	return nil
}

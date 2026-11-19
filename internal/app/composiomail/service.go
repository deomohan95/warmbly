// Package composiomail brokers the small set of Composio operations required
// by warmup while keeping the workspace API key on the control plane.
package composiomail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/warmbly/warmbly/internal/app/cipher"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
)

const maxArgumentsBytes = 256 << 10

type Mailboxes interface {
	GetByID(context.Context, uuid.UUID) (*models.Email, *errx.Error)
}

type Connections interface {
	Get(context.Context, uuid.UUID, uuid.UUID) (*models.VendorConnection, error)
}

type Executor interface {
	Execute(context.Context, string, string, string, map[string]any) (json.RawMessage, error)
}

type Deps struct {
	Mailboxes   Mailboxes
	Connections Connections
	Cipher      cipher.CipherService
	Executor    Executor
}

type Service struct {
	mailboxes   Mailboxes
	connections Connections
	cipher      cipher.CipherService
	executor    Executor
}

func New(d Deps) *Service {
	if d.Executor == nil {
		d.Executor = newHTTPExecutor(composioAPIBaseURL, nil)
	}
	return &Service{mailboxes: d.Mailboxes, connections: d.Connections, cipher: d.Cipher, executor: d.Executor}
}

func (s *Service) Execute(ctx context.Context, mailboxID uuid.UUID, in models.ComposioMailRequest) (*models.ComposioMailResponse, *errx.Error) {
	if s == nil || s.mailboxes == nil || s.connections == nil || s.cipher == nil || s.executor == nil {
		return nil, errx.InternalError()
	}
	if forbiddenArgument(in.Arguments) {
		return nil, invalidRequest("Credentials cannot be supplied to this endpoint.")
	}
	rawArguments, err := json.Marshal(in.Arguments)
	if err != nil || len(rawArguments) > maxArgumentsBytes {
		return nil, invalidRequest("Mail action arguments are invalid or too large.")
	}

	mailbox, xerr := s.mailboxes.GetByID(ctx, mailboxID)
	if xerr != nil {
		return nil, xerr
	}
	if mailbox == nil {
		return nil, errx.ErrNotFound
	}
	if !mailbox.WarmupOnly() || mailbox.OrganizationID == nil || mailbox.VendorConnectionID == nil || strings.TrimSpace(mailbox.VendorMailboxID) == "" {
		return nil, invalidRequest("Mailbox is not a Composio warmup mailbox.")
	}
	action, ok := actionFor(mailbox.Provider, in.Operation)
	if !ok {
		return nil, invalidRequest("Mail operation is not supported for this provider.")
	}

	connection, err := s.connections.Get(ctx, *mailbox.OrganizationID, *mailbox.VendorConnectionID)
	if err != nil {
		return nil, errx.InternalError()
	}
	if connection == nil {
		return nil, errx.ErrNotFound
	}
	if connection.ID != *mailbox.VendorConnectionID || connection.OrganizationID != *mailbox.OrganizationID || connection.Vendor != "composio" || connection.Status != "active" || connection.Credentials == "" {
		return nil, invalidRequest("Composio connection is unavailable.")
	}
	key, err := s.openKey(ctx, connection)
	if err != nil {
		return nil, errx.InternalError()
	}
	data, err := s.executor.Execute(ctx, key, mailbox.VendorMailboxID, action, in.Arguments)
	if err != nil {
		return nil, providerError(err)
	}
	return &models.ComposioMailResponse{Data: data}, nil
}

func (s *Service) openKey(ctx context.Context, connection *models.VendorConnection) (string, error) {
	ciph, err := s.cipher.Cipher(ctx, connection.OrganizationID)
	if err != nil {
		return "", err
	}
	plain, err := ciph.Decrypt(ctx, connection.Credentials)
	if err != nil {
		return "", err
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(plain), &fields); err != nil {
		return "", err
	}
	key := strings.TrimSpace(fields["api_key"])
	if key == "" {
		return "", errors.New("composio credentials contain no API key")
	}
	return key, nil
}

func invalidRequest(message string) *errx.Error {
	return errx.NewWithIdentifier(errx.BadRequest, "composio_mail_invalid", message)
}

func providerError(err error) *errx.Error {
	var p *ProviderError
	if !errors.As(err, &p) {
		return errx.NewWithIdentifier(errx.ServiceUnavailable, "composio_unavailable", "Composio is temporarily unavailable.")
	}
	switch p.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return errx.NewWithIdentifier(errx.BadRequest, "composio_key_invalid", "The Composio connection needs a valid API key.")
	case http.StatusTooManyRequests:
		xerr := errx.NewWithIdentifier(errx.TooManyRequests, "composio_rate_limited", "Composio is rate limiting mail actions.")
		xerr.RetryAfter = p.RetryAfter
		return xerr
	case http.StatusNotFound:
		return errx.ErrNotFound
	default:
		return errx.NewWithIdentifier(errx.ServiceUnavailable, "composio_unavailable", "Composio is temporarily unavailable.")
	}
}

func actionFor(provider string, operation models.ComposioMailOperation) (string, bool) {
	var actions map[models.ComposioMailOperation]string
	switch provider {
	case string(models.InboxProviderGoogle):
		actions = gmailActions
	case string(models.InboxProviderOutlook):
		actions = outlookActions
	default:
		return "", false
	}
	action, ok := actions[operation]
	return action, ok
}

var gmailActions = map[models.ComposioMailOperation]string{
	models.ComposioMailSend: "GMAIL_SEND_EMAIL", models.ComposioMailReply: "GMAIL_REPLY_TO_THREAD",
	models.ComposioMailSearchWarmup: "GMAIL_FETCH_EMAILS", models.ComposioMailMarkRead: "GMAIL_ADD_LABEL_TO_EMAIL",
	models.ComposioMailStar: "GMAIL_ADD_LABEL_TO_EMAIL", models.ComposioMailImportant: "GMAIL_ADD_LABEL_TO_EMAIL",
	models.ComposioMailRescue: "GMAIL_ADD_LABEL_TO_EMAIL", models.ComposioMailDelete: "GMAIL_DELETE_MESSAGE",
	models.ComposioMailVerifyRemoval: "GMAIL_FETCH_MESSAGE_BY_MESSAGE_ID",
}

var outlookActions = map[models.ComposioMailOperation]string{
	models.ComposioMailSend: "OUTLOOK_SEND_EMAIL", models.ComposioMailReply: "OUTLOOK_REPLY_EMAIL",
	models.ComposioMailSearchWarmup: "OUTLOOK_SEARCH_MESSAGES", models.ComposioMailMarkRead: "OUTLOOK_UPDATE_EMAIL",
	models.ComposioMailStar: "OUTLOOK_UPDATE_EMAIL", models.ComposioMailImportant: "OUTLOOK_UPDATE_EMAIL",
	models.ComposioMailRescue: "OUTLOOK_MOVE_MESSAGE", models.ComposioMailDelete: "OUTLOOK_DELETE_MESSAGE",
	models.ComposioMailVerifyRemoval: "OUTLOOK_GET_MESSAGE",
}

func forbiddenArgument(v any) bool {
	switch value := v.(type) {
	case map[string]any:
		for key, child := range value {
			normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "-", "_"), " ", "_"))
			if normalized == "api_key" || normalized == "authorization" || normalized == "x_api_key" || forbiddenArgument(child) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if forbiddenArgument(child) {
				return true
			}
		}
	}
	return false
}

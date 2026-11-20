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
	"github.com/warmbly/warmbly/internal/pkg/mailhdr"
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

type WarmupAccess interface {
	MatchArrival(context.Context, uuid.UUID, string, string, string) (uuid.UUID, bool, error)
	CanAct(context.Context, uuid.UUID, uuid.UUID, string) (bool, error)
}

type Deps struct {
	Mailboxes   Mailboxes
	Connections Connections
	Cipher      cipher.CipherService
	Executor    Executor
	Warmup      WarmupAccess
}

type Service struct {
	mailboxes   Mailboxes
	connections Connections
	cipher      cipher.CipherService
	executor    Executor
	warmup      WarmupAccess
}

func New(d Deps) *Service {
	if d.Executor == nil {
		d.Executor = newHTTPExecutor(composioAPIBaseURL, nil)
	}
	return &Service{mailboxes: d.Mailboxes, connections: d.Connections, cipher: d.Cipher, executor: d.Executor, warmup: d.Warmup}
}

func (s *Service) Execute(ctx context.Context, mailboxID uuid.UUID, in models.ComposioMailRequest) (*models.ComposioMailResponse, *errx.Error) {
	if s == nil || s.mailboxes == nil || s.connections == nil || s.cipher == nil || s.executor == nil || s.warmup == nil {
		return nil, errx.InternalError()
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
	if mailbox.Provider != string(models.InboxProviderGoogle) {
		return nil, invalidRequest("Only Gmail Composio mailboxes are supported.")
	}
	arguments, xerr := s.gmailArguments(ctx, mailboxID, in)
	if xerr != nil {
		return nil, xerr
	}
	if in.Operation == models.ComposioMailMatchWarmup {
		messageID, _ := arguments["message_id"].(string)
		if !mailhdr.ValidMessageID(messageID) {
			return nil, invalidRequest("A valid observed Message-ID is required.")
		}
		messageID = strings.TrimSpace(messageID)
		token, ok, err := s.warmup.MatchArrival(ctx, mailboxID, stringValue(arguments["sender"]), messageID, stringValue(arguments["subject"]))
		if err != nil {
			return nil, errx.InternalError()
		}
		if !ok {
			return &models.ComposioMailResponse{}, nil
		}
		return &models.ComposioMailResponse{Token: token.String()}, nil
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
	data, err := s.executor.Execute(ctx, key, mailbox.VendorMailboxID, action, arguments)
	if err != nil {
		return nil, providerError(err)
	}
	return &models.ComposioMailResponse{Data: data}, nil
}

var gmailArgumentKeys = map[models.ComposioMailOperation]map[string]bool{
	models.ComposioMailSend:         keys("recipient_email", "extra_recipients", "cc", "bcc", "body", "subject", "is_html", "include_signature", "user_id"),
	models.ComposioMailReply:        keys("recipient_email", "extra_recipients", "cc", "bcc", "message_body", "thread_id", "is_html", "include_signature", "user_id", "internal_id"),
	models.ComposioMailSearchWarmup: keys("query", "max_results", "include_payload", "include_spam_trash", "verbose", "page_token", "user_id"),
	models.ComposioMailMatchWarmup:  keys("sender", "message_id", "subject"),
	models.ComposioMailMarkRead:     keys("message_id", "remove_label_ids", "user_id", "internal_id"),
	models.ComposioMailStar:         keys("message_id", "add_label_ids", "user_id", "internal_id"),
	models.ComposioMailImportant:    keys("message_id", "add_label_ids", "user_id", "internal_id"),
	models.ComposioMailRescue:       keys("message_id", "add_label_ids", "remove_label_ids", "user_id", "internal_id"),
	models.ComposioMailDelete:       keys("message_id", "user_id", "internal_id"),
}

func keys(values ...string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, value := range values {
		out[value] = true
	}
	return out
}

func (s *Service) gmailArguments(ctx context.Context, mailbox uuid.UUID, in models.ComposioMailRequest) (map[string]any, *errx.Error) {
	allowed, ok := gmailArgumentKeys[in.Operation]
	if !ok {
		return nil, invalidRequest("Mail operation is not supported.")
	}
	out := make(map[string]any, len(in.Arguments))
	for key, value := range in.Arguments {
		if !allowed[key] || !safeArgument(value) {
			return nil, invalidRequest("Mail action arguments are invalid.")
		}
		out[key] = value
	}
	if in.Operation != models.ComposioMailMatchWarmup {
		out["user_id"] = "me"
	}
	if in.Operation == models.ComposioMailReply || in.Operation == models.ComposioMailMarkRead || in.Operation == models.ComposioMailStar ||
		in.Operation == models.ComposioMailImportant || in.Operation == models.ComposioMailRescue || in.Operation == models.ComposioMailDelete {
		internalID, err := uuid.Parse(stringValue(out["internal_id"]))
		handle := stringValue(out["message_id"])
		if in.Operation == models.ComposioMailReply {
			handle = stringValue(out["thread_id"])
		}
		if err != nil || handle == "" {
			return nil, invalidRequest("Verified warmup message context is required.")
		}
		permitted, err := s.warmup.CanAct(ctx, mailbox, internalID, handle)
		if err != nil {
			return nil, errx.InternalError()
		}
		if !permitted {
			return nil, errx.ErrNotFound
		}
		delete(out, "internal_id")
	}
	return out, nil
}

func safeArgument(value any) bool {
	switch value := value.(type) {
	case string:
		return len(value) <= maxArgumentsBytes
	case bool, float64, int, nil:
		return true
	case []string:
		return len(value) <= 50
	case []any:
		if len(value) > 50 {
			return false
		}
		for _, item := range value {
			if text, ok := item.(string); !ok || len(text) > 1024 {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func stringValue(value any) string {
	text, _ := value.(string)
	return strings.TrimSpace(text)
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
		return errx.NewWithIdentifier(errx.Unauthorized, "composio_key_invalid", "The Composio connection needs a valid API key.")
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
	if provider != string(models.InboxProviderGoogle) {
		return "", false
	}
	action, ok := gmailActions[operation]
	return action, ok
}

var gmailActions = map[models.ComposioMailOperation]string{
	models.ComposioMailSend: "GMAIL_SEND_EMAIL", models.ComposioMailReply: "GMAIL_REPLY_TO_THREAD",
	models.ComposioMailSearchWarmup: "GMAIL_FETCH_EMAILS", models.ComposioMailMarkRead: "GMAIL_ADD_LABEL_TO_EMAIL",
	models.ComposioMailStar: "GMAIL_ADD_LABEL_TO_EMAIL", models.ComposioMailImportant: "GMAIL_ADD_LABEL_TO_EMAIL",
	models.ComposioMailRescue: "GMAIL_ADD_LABEL_TO_EMAIL", models.ComposioMailDelete: "GMAIL_DELETE_MESSAGE",
}

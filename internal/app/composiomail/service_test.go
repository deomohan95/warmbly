package composiomail

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/warmbly/warmbly/internal/app/cipher"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
)

type mailboxStore struct {
	mailbox *models.Email
	xerr    *errx.Error
}

func (s mailboxStore) GetByID(context.Context, uuid.UUID) (*models.Email, *errx.Error) {
	return s.mailbox, s.xerr
}

type connectionStore struct {
	connection *models.VendorConnection
	err        error
}

func (s connectionStore) Get(context.Context, uuid.UUID, uuid.UUID) (*models.VendorConnection, error) {
	return s.connection, s.err
}

type executeCall struct {
	key, account, action string
	arguments            map[string]any
}

type fakeExecutor struct {
	call executeCall
	data json.RawMessage
	err  error
}

type warmupAccess struct {
	token   uuid.UUID
	allowed bool
}

func (w warmupAccess) MatchArrival(context.Context, uuid.UUID, string, string, string) (uuid.UUID, bool, error) {
	return w.token, w.token != uuid.Nil, nil
}

func (w warmupAccess) CanAct(context.Context, uuid.UUID, uuid.UUID, string) (bool, error) {
	return w.allowed, nil
}

func (e *fakeExecutor) Execute(_ context.Context, key, account, action string, arguments map[string]any) (json.RawMessage, error) {
	e.call = executeCall{key: key, account: account, action: action, arguments: arguments}
	return e.data, e.err
}

func composioFixture(t *testing.T, provider string) (*Service, *fakeExecutor, *models.Email) {
	t.Helper()
	org, connectionID := uuid.New(), uuid.New()
	keys := cipher.NewStatic([]byte(strings.Repeat("k", 32)))
	ciph, err := keys.Cipher(t.Context(), org)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"api_key": "cmp-secret"})
	sealed, err := ciph.Encrypt(t.Context(), string(raw))
	if err != nil {
		t.Fatal(err)
	}
	mailbox := &models.Email{
		ID: uuid.New(), OrganizationID: &org, Provider: provider, Vendor: "composio",
		VendorConnectionID: &connectionID, VendorMailboxID: "ca_123",
	}
	executor := &fakeExecutor{data: json.RawMessage(`{"id":"provider-message"}`)}
	service := New(Deps{
		Mailboxes: mailboxStore{mailbox: mailbox},
		Connections: connectionStore{connection: &models.VendorConnection{
			ID: connectionID, OrganizationID: org, Vendor: "composio", Status: "active", Credentials: sealed,
		}},
		Cipher: keys, Executor: executor, Warmup: warmupAccess{allowed: true},
	})
	return service, executor, mailbox
}

func TestComposioBrokerMapsOnlyAllowedProviderActions(t *testing.T) {
	tests := []struct {
		provider, operation, action string
	}{
		{"gmail", "send", "GMAIL_SEND_EMAIL"},
		{"gmail", "reply", "GMAIL_REPLY_TO_THREAD"},
		{"gmail", "search_warmup", "GMAIL_FETCH_EMAILS"},
		{"gmail", "mark_read", "GMAIL_ADD_LABEL_TO_EMAIL"},
		{"gmail", "star", "GMAIL_ADD_LABEL_TO_EMAIL"},
		{"gmail", "important", "GMAIL_ADD_LABEL_TO_EMAIL"},
		{"gmail", "rescue", "GMAIL_ADD_LABEL_TO_EMAIL"},
		{"gmail", "delete", "GMAIL_DELETE_MESSAGE"},
	}
	for _, tc := range tests {
		t.Run(tc.provider+"/"+tc.operation, func(t *testing.T) {
			svc, executor, box := composioFixture(t, tc.provider)
			operation := models.ComposioMailOperation(tc.operation)
			out, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: operation, Arguments: validArguments(operation)})
			if xerr != nil || string(out.Data) != `{"id":"provider-message"}` {
				t.Fatalf("response = %+v, error = %v", out, xerr)
			}
			if executor.call.action != tc.action || executor.call.account != "ca_123" || executor.call.key != "cmp-secret" {
				t.Fatalf("call = %+v, want action %s", executor.call, tc.action)
			}
		})
	}
}

func validArguments(operation models.ComposioMailOperation) map[string]any {
	switch operation {
	case models.ComposioMailSend:
		return map[string]any{"recipient_email": "to@example.test", "subject": "hello"}
	case models.ComposioMailSearchWarmup:
		return map[string]any{"query": "after:1"}
	case models.ComposioMailReply:
		return map[string]any{"thread_id": "abc123", "internal_id": uuid.NewString()}
	default:
		return map[string]any{"message_id": "abc123", "internal_id": uuid.NewString()}
	}
}

func TestComposioBrokerRejectsMailboxAndSecretConfusion(t *testing.T) {
	t.Run("outlook mailbox", func(t *testing.T) {
		svc, executor, box := composioFixture(t, "outlook")
		if _, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: "send"}); xerr == nil || xerr.Code != errx.BadRequest || executor.call.action != "" {
			t.Fatalf("error = %v, call = %+v", xerr, executor.call)
		}
	})
	t.Run("missing mailbox", func(t *testing.T) {
		svc, _, _ := composioFixture(t, "gmail")
		svc.mailboxes = mailboxStore{xerr: errx.ErrNotFound}
		if _, xerr := svc.Execute(t.Context(), uuid.New(), models.ComposioMailRequest{Operation: "send"}); !errors.Is(xerr, errx.ErrNotFound) {
			t.Fatalf("error = %v", xerr)
		}
	})
	t.Run("native mailbox", func(t *testing.T) {
		svc, _, box := composioFixture(t, "gmail")
		box.Vendor = ""
		if _, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: "send"}); xerr == nil || xerr.Code != errx.BadRequest {
			t.Fatalf("error = %v", xerr)
		}
	})
	t.Run("link belongs to another organization", func(t *testing.T) {
		svc, _, box := composioFixture(t, "gmail")
		svc.connections = connectionStore{connection: nil}
		if _, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: "send"}); !errors.Is(xerr, errx.ErrNotFound) {
			t.Fatalf("error = %v", xerr)
		}
	})
	t.Run("inactive or wrong vendor connection", func(t *testing.T) {
		svc, _, box := composioFixture(t, "gmail")
		svc.connections = connectionStore{connection: &models.VendorConnection{ID: *box.VendorConnectionID, OrganizationID: *box.OrganizationID, Vendor: "inboxkit", Status: "active"}}
		if _, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: "send"}); xerr == nil || xerr.Code != errx.BadRequest {
			t.Fatalf("error = %v", xerr)
		}
	})
	t.Run("unsupported operation", func(t *testing.T) {
		svc, executor, box := composioFixture(t, "gmail")
		if _, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: "forward"}); xerr == nil || xerr.Code != errx.BadRequest {
			t.Fatalf("error = %v", xerr)
		}
		if executor.call.action != "" {
			t.Fatal("unsupported operation reached Composio")
		}
	})
	t.Run("request cannot supply a key", func(t *testing.T) {
		svc, executor, box := composioFixture(t, "gmail")
		_, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: "send", Arguments: map[string]any{"api_key": "attacker"}})
		if xerr == nil || xerr.Code != errx.BadRequest || executor.call.action != "" {
			t.Fatalf("error = %v, call = %+v", xerr, executor.call)
		}
	})
}

func TestComposioBrokerMatchesBeforePersistingAndBindsActions(t *testing.T) {
	token := uuid.New()
	t.Run("match does not call provider", func(t *testing.T) {
		svc, executor, box := composioFixture(t, "gmail")
		svc.warmup = warmupAccess{token: token}
		out, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: models.ComposioMailMatchWarmup, Arguments: map[string]any{
			"sender": "partner@example.test", "message_id": "<warm@example.test>", "subject": "hello",
		}})
		if xerr != nil || out.Token != token.String() || executor.call.action != "" {
			t.Fatalf("response = %+v, error = %v, call = %+v", out, xerr, executor.call)
		}
	})
	t.Run("match requires an observed message id", func(t *testing.T) {
		svc, executor, box := composioFixture(t, "gmail")
		svc.warmup = warmupAccess{token: token}
		out, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: models.ComposioMailMatchWarmup, Arguments: map[string]any{
			"sender": "partner@example.test", "subject": "hello",
		}})
		if xerr == nil || xerr.Code != errx.BadRequest || out != nil || executor.call.action != "" {
			t.Fatalf("response = %+v, error = %v, call = %+v", out, xerr, executor.call)
		}
	})
	t.Run("unverified message cannot be changed", func(t *testing.T) {
		svc, executor, box := composioFixture(t, "gmail")
		svc.warmup = warmupAccess{allowed: false}
		_, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: models.ComposioMailMarkRead, Arguments: validArguments(models.ComposioMailMarkRead)})
		if !errors.Is(xerr, errx.ErrNotFound) || executor.call.action != "" {
			t.Fatalf("error = %v, call = %+v", xerr, executor.call)
		}
	})
}

func TestComposioBrokerReturnsBoundedRateLimitMetadata(t *testing.T) {
	svc, executor, box := composioFixture(t, "gmail")
	executor.err = &ProviderError{Status: 429, RetryAfter: 17, Message: "provider detail that is not returned"}
	_, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: "search_warmup"})
	if xerr == nil || xerr.Code != errx.TooManyRequests || xerr.RetryAfter != 17 || strings.Contains(xerr.Message, "provider detail") {
		t.Fatalf("error = %+v", xerr)
	}
}

func TestComposioBrokerMapsInvalidKeyWithoutProviderDetail(t *testing.T) {
	svc, executor, box := composioFixture(t, "gmail")
	executor.err = &ProviderError{Status: 401, Message: "secret upstream diagnostic"}
	_, xerr := svc.Execute(t.Context(), box.ID, models.ComposioMailRequest{Operation: models.ComposioMailSend})
	if xerr == nil || xerr.Code != errx.Unauthorized || xerr.ResponseCode() != "composio_key_invalid" || strings.Contains(xerr.Message, "upstream") {
		t.Fatalf("error = %+v", xerr)
	}
}

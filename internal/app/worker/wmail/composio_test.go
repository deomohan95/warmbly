package wmail

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
)

type composioCall struct {
	reply     bool
	operation models.ComposioMailOperation
	arguments map[string]any
}

type composioClientStub struct {
	calls    []composioCall
	response *models.ComposioMailResponse
	err      error
	removed  bool
}

func (c *composioClientStub) Send(_ context.Context, _ uuid.UUID, reply bool, arguments map[string]any) (*models.ComposioMailResponse, error) {
	c.calls = append(c.calls, composioCall{reply: reply, arguments: arguments})
	return c.response, c.err
}

func (c *composioClientStub) SearchWarmup(context.Context, uuid.UUID, map[string]any) (*models.ComposioMailResponse, error) {
	return nil, errors.New("unexpected search")
}

func (c *composioClientStub) Act(_ context.Context, _ uuid.UUID, operation models.ComposioMailOperation, arguments map[string]any) (*models.ComposioMailResponse, error) {
	c.calls = append(c.calls, composioCall{operation: operation, arguments: arguments})
	return c.response, c.err
}

func (c *composioClientStub) VerifyRemoval(context.Context, uuid.UUID, map[string]any) (bool, error) {
	return c.removed, c.err
}

func TestComposioWarmupSendThreadsAndNormalizesResults(t *testing.T) {
	tests := []struct {
		name, provider string
		data           string
		wantProvider   string
		wantThread     string
	}{
		{"gmail", "gmail", `{"id":"gmail-1","threadId":"thread-1","rfc_message_id":"<stamped@gmail.test>"}`, "gmail-1", "thread-1"},
		{"outlook", "outlook", `{"id":"graph-1","conversationId":"conversation-1","internetMessageId":"<stamped@outlook.test>"}`, "graph-1", "conversation-1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &composioClientStub{response: &models.ComposioMailResponse{Data: json.RawMessage(tc.data)}}
			mail := &WMail{ID: uuid.New(), Email: "sender@example.test", EmailType: models.InboxProvider(tc.provider),
				ComposioData: &ComposioData{Client: client}}
			req := &SendRequest{
				To: []string{"recipient@example.test"}, MessageID: "<minted@example.test>", Subject: "hello",
				BodyPlain: "body", InReplyTo: "<parent@example.test>", References: "<root@example.test> <parent@example.test>",
				Parent:   &models.EmailParent{MessageID: "parent@example.test", ThreadID: "provider-thread"},
				IsWarmup: true, WarmupToken: "warm-token",
			}
			got := mail.Send(t.Context(), req)
			if !got.Success || got.MessageID != "<stamped@"+tc.name+".test>" || got.ProviderMsgID != tc.wantProvider || got.ThreadID != tc.wantThread {
				t.Fatalf("result = %+v", got)
			}
			if len(client.calls) != 1 || !client.calls[0].reply {
				t.Fatalf("calls = %+v, want one reply", client.calls)
			}
			if _, unsupported := client.calls[0].arguments["headers"]; unsupported {
				t.Fatalf("unsupported custom headers reached Composio: %#v", client.calls[0].arguments)
			}
			if client.calls[0].arguments["thread_id"] != "provider-thread" && client.calls[0].arguments["message_id"] != "provider-thread" {
				t.Fatalf("reply lost provider thread: %#v", client.calls[0].arguments)
			}
		})
	}
}

func TestComposioOpeningSendUsesSupportedProviderArguments(t *testing.T) {
	client := &composioClientStub{response: &models.ComposioMailResponse{Data: json.RawMessage(`{"id":"gmail-1"}`)}}
	mail := &WMail{ID: uuid.New(), EmailType: models.InboxProviderGoogle, ComposioData: &ComposioData{Client: client}}
	got := mail.Send(t.Context(), &SendRequest{To: []string{"one@example.test", "two@example.test"}, Subject: "subject", BodyPlain: "body", MessageID: "<minted@test>", IsWarmup: true, WarmupToken: "token"})
	if !got.Success || len(client.calls) != 1 || client.calls[0].reply || client.calls[0].arguments["recipient_email"] != "one@example.test" || client.calls[0].arguments["subject"] != "subject" {
		t.Fatalf("result = %+v calls = %#v", got, client.calls)
	}
}

func TestComposioReplyWithoutProviderHandleFallsBackToOpeningSend(t *testing.T) {
	client := &composioClientStub{response: &models.ComposioMailResponse{Data: json.RawMessage(`{"id":"gmail-1"}`)}}
	mail := &WMail{ID: uuid.New(), EmailType: models.InboxProviderGoogle, ComposioData: &ComposioData{Client: client}}
	got := mail.Send(t.Context(), &SendRequest{
		To: []string{"recipient@example.test"}, Subject: "Re: subject", BodyPlain: "body",
		MessageID: "<minted@test>", InReplyTo: "<parent@test>", IsWarmup: true,
	})
	if !got.Success || len(client.calls) != 1 || client.calls[0].reply || client.calls[0].arguments["subject"] != "Re: subject" {
		t.Fatalf("result = %+v calls = %#v", got, client.calls)
	}
}

func TestComposioMailboxRefusesNonWarmupSend(t *testing.T) {
	client := &composioClientStub{}
	mail := &WMail{ID: uuid.New(), EmailType: models.InboxProviderGoogle, ComposioData: &ComposioData{Client: client}}
	got := mail.Send(t.Context(), &SendRequest{To: []string{"recipient@example.test"}, MessageID: "<campaign@example.test>"})
	if got.Error == nil || got.Error.Code != errx.MailErrorCodeUnsupported || len(client.calls) != 0 {
		t.Fatalf("result = %+v, calls = %+v", got, client.calls)
	}
}

func TestComposioSendMapsBrokerRefusals(t *testing.T) {
	client := &composioClientStub{err: errors.New("broker down")}
	mail := &WMail{ID: uuid.New(), EmailType: models.InboxProviderGoogle, ComposioData: &ComposioData{Client: client}}
	got := mail.sendViaComposio(t.Context(), &SendRequest{IsWarmup: true}, "")
	if got.Error == nil || got.Error.Code != errx.MailErrorCodeServerUnreachable {
		t.Fatalf("result = %+v", got)
	}
}

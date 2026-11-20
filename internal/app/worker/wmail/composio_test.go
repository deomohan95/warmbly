package wmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/repository"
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
	matchErr error
	searches []map[string]any
	matches  []map[string]any
	match    func(map[string]any) string
}

func (c *composioClientStub) Send(_ context.Context, _ uuid.UUID, reply bool, arguments map[string]any) (*models.ComposioMailResponse, error) {
	c.calls = append(c.calls, composioCall{reply: reply, arguments: arguments})
	return c.response, c.err
}

func (c *composioClientStub) SearchWarmup(_ context.Context, _ uuid.UUID, arguments map[string]any) (*models.ComposioMailResponse, error) {
	c.searches = append(c.searches, arguments)
	return c.response, c.err
}

func (c *composioClientStub) MatchWarmup(_ context.Context, _ uuid.UUID, arguments map[string]any) (string, error) {
	c.matches = append(c.matches, arguments)
	if c.matchErr != nil {
		return "", c.matchErr
	}
	if c.err != nil {
		return "", c.err
	}
	if c.match != nil {
		return c.match(arguments), nil
	}
	return "", nil
}

func (c *composioClientStub) Act(_ context.Context, _ uuid.UUID, operation models.ComposioMailOperation, arguments map[string]any) (*models.ComposioMailResponse, error) {
	c.calls = append(c.calls, composioCall{operation: operation, arguments: arguments})
	return c.response, c.err
}

func TestComposioWarmupSendThreadsAndNormalizesResults(t *testing.T) {
	tests := []struct {
		name, provider string
		data           string
		wantProvider   string
		wantThread     string
	}{
		{"gmail", "gmail", `{"id":"gmail-1","threadId":"thread-1","rfc_message_id":"<stamped@gmail.test>"}`, "gmail-1", "thread-1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &composioClientStub{response: &models.ComposioMailResponse{Data: json.RawMessage(tc.data)}}
			mail := &WMail{ID: uuid.New(), Email: "sender@example.test", EmailType: models.InboxProvider(tc.provider),
				ComposioData: &ComposioData{Client: client}}
			req := &SendRequest{
				To: []string{"recipient@example.test"}, MessageID: "<minted@example.test>", Subject: "hello",
				BodyPlain: "body", InReplyTo: "<parent@example.test>", References: "<root@example.test> <parent@example.test>",
				Parent:   &models.EmailParent{ID: uuid.New(), MessageID: "parent@example.test", ThreadID: "provider-thread"},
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

func TestComposioWarmupPollNormalizesAndDurablyAdmitsRecentMessages(t *testing.T) {
	token := uuid.NewString()
	client := &composioClientStub{response: &models.ComposioMailResponse{Data: json.RawMessage(`{
		"messages":[
			{"messageId":"gmail-1","threadId":"thread-1","labelIds":["SPAM","UNREAD"],"messageTimestamp":"2025-11-18T22:26:40Z","payload":{"headers":[
				{"name":"Message-ID","value":"<warm-1@example.test>"},
				{"name":"From","value":"Partner <partner@example.test>"},
				{"name":"To","value":"seed@example.test"},
				{"name":"Subject","value":"A quick question"}
			]}},
			{"messageId":"ordinary","threadId":"ordinary-thread","labelIds":["INBOX"],"payload":{"headers":[
				{"name":"Message-ID","value":"<ordinary@example.test>"},
				{"name":"From","value":"news@example.test"},
				{"name":"Subject","value":"Private account mail"}
			]}}
		]
	}`)}, match: func(arguments map[string]any) string {
		if arguments["sender"] == "partner@example.test" {
			return token
		}
		return ""
	}}
	messages := &durableTestMap{recoveryMessageMap: recoveryMessageMap{data: map[string]repository.EmailMessageData{}}, pending: map[string]*repository.PendingArrival{}}
	storage := &retainedArrivalStore{body: map[string][]byte{}}
	mail := &WMail{
		ID: uuid.New(), UserID: uuid.New(), Email: "seed@example.test", EmailType: models.InboxProviderGoogle,
		ComposioData: &ComposioData{Client: client}, EmailMessageMapRepository: messages, Storage: storage,
		onEvent: func(models.JobEventType, any) error { return nil },
	}
	if err := mail.PollComposioWarmup(t.Context(), time.Unix(1763499700, 0)); err != nil {
		t.Fatal(err)
	}
	if len(client.searches) != 1 || !strings.Contains(client.searches[0]["query"].(string), "after:") {
		t.Fatalf("searches = %#v", client.searches)
	}
	if len(messages.pending) != 1 || messages.pending["gmail-1"] == nil {
		t.Fatalf("pending = %#v", messages.pending)
	}
	if !messages.pending["gmail-1"].Arrival.WarmupOnly {
		t.Fatal("Composio arrival was not marked warmup-only")
	}
	got := messages.pending["gmail-1"].Arrival.Message
	if got.MessageID != "<warm-1@example.test>" || got.ThreadID != "thread-1" || got.Folder != models.FolderSpam || got.Subject != "A quick question" || got.BodyText != "" {
		t.Fatalf("message = %+v", got)
	}
	if models.SeenFromFlags(got.Flags) || !strings.Contains(strings.Join(got.Flags, " "), token) {
		t.Fatalf("flags = %#v", got.Flags)
	}

	// The overlapping next poll sees the same provider id but creates no
	// second durable arrival.
	if err := mail.PollComposioWarmup(t.Context(), time.Unix(1763499800, 0)); err != nil || len(messages.pending) != 1 {
		t.Fatalf("repeat poll err=%v pending=%d", err, len(messages.pending))
	}
}

func TestComposioPollErrorsDoNotAdvanceTheWindow(t *testing.T) {
	client := &composioClientStub{err: &repository.ComposioMailRefused{Status: 429, RetryAfter: 17}}
	mail := &WMail{ID: uuid.New(), EmailType: models.InboxProviderGoogle, ComposioData: &ComposioData{Client: client}}
	since := time.Now().Add(-time.Minute)
	if err := mail.PollComposioWarmup(t.Context(), since); err == nil {
		t.Fatal("rate limit was swallowed")
	}
	if len(client.searches) != 1 || !strings.Contains(client.searches[0]["query"].(string), "after:"+fmt.Sprint(since.Unix())) {
		t.Fatalf("searches = %#v", client.searches)
	}
	if got := composioPollBackoff(client.err, 3); got != 17*time.Second {
		t.Fatalf("rate-limit backoff = %v", got)
	}
}

func TestComposioPendingMatchFailsThePollForRetry(t *testing.T) {
	client := &composioClientStub{
		response: &models.ComposioMailResponse{Data: json.RawMessage(`{"messages":[{"messageId":"gmail-1","payload":{"headers":[{"name":"Message-ID","value":"<warm@example.test>"},{"name":"From","value":"partner@example.test"},{"name":"Subject","value":"hello"}]}}]}`)},
		matchErr: repository.ErrWarmupDeliveryPending,
	}
	messages := &durableTestMap{recoveryMessageMap: recoveryMessageMap{data: map[string]repository.EmailMessageData{}}, pending: map[string]*repository.PendingArrival{}}
	mail := &WMail{ID: uuid.New(), EmailType: models.InboxProviderGoogle, ComposioData: &ComposioData{Client: client}, EmailMessageMapRepository: messages}
	since := time.Now().Add(-time.Minute)
	if err := mail.PollComposioWarmup(t.Context(), since); !errors.Is(err, repository.ErrWarmupDeliveryPending) {
		t.Fatalf("pending match error=%v", err)
	}
	if len(client.searches) != 1 || len(messages.pending) != 0 {
		t.Fatalf("searches=%d pending=%d", len(client.searches), len(messages.pending))
	}
}

func TestComposioPollSkipsMalformedMessageIDAndContinuesPage(t *testing.T) {
	token := uuid.NewString()
	client := &composioClientStub{
		response: &models.ComposioMailResponse{Data: json.RawMessage(`{"messages":[
			{"messageId":"bad","payload":{"headers":[{"name":"Message-ID","value":"\u000b<bad@example.test>\u000c"},{"name":"From","value":"bad@example.test"},{"name":"Subject","value":"bad"}]}},
			{"messageId":"good","payload":{"headers":[{"name":"Message-ID","value":"<good@example.test>"},{"name":"From","value":"partner@example.test"},{"name":"Subject","value":"good"}]}}
		]}`)},
		match: func(arguments map[string]any) string { return token },
	}
	messages := &durableTestMap{recoveryMessageMap: recoveryMessageMap{data: map[string]repository.EmailMessageData{}}, pending: map[string]*repository.PendingArrival{}}
	storage := &retainedArrivalStore{body: map[string][]byte{}}
	mail := &WMail{ID: uuid.New(), UserID: uuid.New(), EmailType: models.InboxProviderGoogle, ComposioData: &ComposioData{Client: client}, EmailMessageMapRepository: messages, Storage: storage, onEvent: func(models.JobEventType, any) error { return nil }}

	if err := mail.PollComposioWarmup(t.Context(), time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(client.matches) != 1 || client.matches[0]["message_id"] != "<good@example.test>" || messages.pending["good"] == nil || messages.pending["bad"] != nil {
		t.Fatalf("matches=%#v pending=%#v", client.matches, messages.pending)
	}
}

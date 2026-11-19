package repository

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/warmbly/warmbly/internal/models"
)

func TestHTTPComposioMailClientUsesOnlyBrokeredMailboxOperations(t *testing.T) {
	mailbox := uuid.New()
	var requests []models.ComposioMailRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/internal/composio/mailboxes/"+mailbox.String()+"/action" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer node-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		var in models.ComposioMailRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		requests = append(requests, in)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"m1"}}`))
	}))
	defer srv.Close()

	client, err := NewHTTPComposioMailClient(srv.URL, "node-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Send(t.Context(), mailbox, false, map[string]any{"subject": "hello"}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Send(t.Context(), mailbox, true, map[string]any{"thread_id": "t1"}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.SearchWarmup(t.Context(), mailbox, map[string]any{"query": "warmbly"}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Act(t.Context(), mailbox, models.ComposioMailStar, map[string]any{"message_id": "m1"}); err != nil {
		t.Fatal(err)
	}
	removed, err := client.VerifyRemoval(t.Context(), mailbox, map[string]any{"message_id": "m1"})
	if err != nil || removed {
		t.Fatalf("removed = %v, error = %v", removed, err)
	}
	want := []models.ComposioMailOperation{models.ComposioMailSend, models.ComposioMailReply, models.ComposioMailSearchWarmup, models.ComposioMailStar, models.ComposioMailVerifyRemoval}
	if len(requests) != len(want) {
		t.Fatalf("requests = %v", requests)
	}
	for i := range want {
		if requests[i].Operation != want[i] {
			t.Fatalf("request %d operation = %s, want %s", i, requests[i].Operation, want[i])
		}
	}
}

func TestHTTPComposioMailClientBoundsResponsesAndPreservesRetry(t *testing.T) {
	t.Run("rate limit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "23")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"composio_rate_limited","message":"wait"}`))
		}))
		defer srv.Close()
		client, _ := NewHTTPComposioMailClient(srv.URL, "token")
		_, err := client.SearchWarmup(t.Context(), uuid.New(), nil)
		var refused *ComposioMailRefused
		if !errors.As(err, &refused) || refused.Status != 429 || refused.RetryAfter != 23 || refused.Code != "composio_rate_limited" {
			t.Fatalf("error = %+v", err)
		}
	})

	t.Run("oversize", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":"` + strings.Repeat("x", maxComposioBrokerResponseBytes) + `"}`))
		}))
		defer srv.Close()
		client, _ := NewHTTPComposioMailClient(srv.URL, "token")
		if _, err := client.SearchWarmup(t.Context(), uuid.New(), nil); !errors.Is(err, ErrComposioBrokerResponseTooLarge) {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("not found means removed only for verification", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
		defer srv.Close()
		client, _ := NewHTTPComposioMailClient(srv.URL, "token")
		removed, err := client.VerifyRemoval(t.Context(), uuid.New(), map[string]any{"message_id": "gone"})
		if err != nil || !removed {
			t.Fatalf("removed = %v, error = %v", removed, err)
		}
	})
}

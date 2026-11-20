package composiomail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComposioProviderClientKeepsKeyInHeaderAndLimitsResponse(t *testing.T) {
	t.Run("executes a fixed tool", func(t *testing.T) {
		var gotKey, gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/connected_accounts/ca_123" {
				_, _ = w.Write([]byte(`{"id":"ca_123","user_id":"user_123"}`))
				return
			}
			gotKey, gotPath = r.Header.Get("x-api-key"), r.URL.Path
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["connected_account_id"] != "ca_123" || body["entity_id"] != "user_123" || body["version"] != "latest" {
				t.Errorf("body = %+v", body)
			}
			if strings.Contains(string(mustJSON(body)), "cmp-secret") {
				t.Fatal("API key leaked into the body")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"successful":true,"data":{"id":"m1"}}`))
		}))
		defer srv.Close()

		client := newHTTPExecutor(srv.URL, srv.Client())
		data, err := client.Execute(context.Background(), "cmp-secret", "ca_123", "GMAIL_SEND_EMAIL", map[string]any{"subject": "hello"})
		if err != nil || string(data) != `{"id":"m1"}` {
			t.Fatalf("data = %s, error = %v", data, err)
		}
		if gotKey != "cmp-secret" || gotPath != "/tools/execute/GMAIL_SEND_EMAIL" {
			t.Fatalf("key/path = %q %q", gotKey, gotPath)
		}
	})

	t.Run("rate limit metadata is bounded", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "999999")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"slow down"}`))
		}))
		defer srv.Close()
		_, err := newHTTPExecutor(srv.URL, srv.Client()).Execute(t.Context(), "key", "ca", "GMAIL_FETCH_EMAILS", nil)
		var provider *ProviderError
		if !errors.As(err, &provider) || provider.Status != 429 || provider.RetryAfter != maxRetryAfterSeconds {
			t.Fatalf("error = %+v", err)
		}
	})

	t.Run("oversize response is refused", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"successful":true,"data":"` + strings.Repeat("x", maxProviderResponseBytes) + `"}`))
		}))
		defer srv.Close()
		_, err := newHTTPExecutor(srv.URL, srv.Client()).Execute(t.Context(), "key", "ca", "GMAIL_FETCH_EMAILS", nil)
		if !errors.Is(err, ErrResponseTooLarge) {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestComposioProviderClientSuppliesConnectedAccountEntity(t *testing.T) {
	lookups := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/connected_accounts/ca_123":
			lookups++
			_, _ = w.Write([]byte(`{"id":"ca_123","user_id":"user_123","status":"ACTIVE","toolkit":{"slug":"gmail"},"auth_config":{"id":"ac_123","auth_scheme":"OAUTH2","is_composio_managed":true,"is_disabled":false},"state":{"authScheme":"OAUTH2","val":{}},"data":{},"status_reason":null,"is_disabled":false,"params":{}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/tools/execute/GMAIL_FETCH_EMAILS":
			var body struct {
				ConnectedAccountID string `json:"connected_account_id"`
				EntityID           string `json:"entity_id"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.ConnectedAccountID != "ca_123" || body.EntityID != "user_123" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"connected account entity required"}`))
				return
			}
			_, _ = w.Write([]byte(`{"successful":true,"data":{"messages":[]},"error":null}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newHTTPExecutor(srv.URL, srv.Client())
	for range 2 {
		if _, err := client.Execute(t.Context(), "key", "ca_123", "GMAIL_FETCH_EMAILS", map[string]any{"user_id": "me"}); err != nil {
			t.Fatal(err)
		}
	}
	if lookups != 1 {
		t.Fatalf("connected account lookups = %d, want 1", lookups)
	}
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

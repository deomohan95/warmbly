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
			gotKey, gotPath = r.Header.Get("x-api-key"), r.URL.Path
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["connected_account_id"] != "ca_123" || body["version"] != "latest" {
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

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

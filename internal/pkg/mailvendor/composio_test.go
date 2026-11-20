package mailvendor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestCatalogIncludesComposio(t *testing.T) {
	d, ok := Lookup(VendorComposio)
	if !ok {
		t.Fatal("Composio is not in the vendor catalog")
	}
	if d.Label != "Composio" || len(d.Fields) != 1 || d.Fields[0].Key != FieldAPIKey || !d.Fields[0].Secret {
		t.Fatalf("Composio descriptor = %+v", d)
	}
	c, err := New(VendorComposio, fieldsFor(VendorComposio))
	if err != nil {
		t.Fatalf("New(composio): %v", err)
	}
	if c.Vendor() != VendorComposio {
		t.Fatalf("Vendor() = %q", c.Vendor())
	}
}

func TestComposioListPagesActiveMailAccountsAndUsesHeaderAuth(t *testing.T) {
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/connected_accounts" && r.URL.Query().Get("cursor") == "":
			writeJSON(w, http.StatusOK, `{
				"items": [
					{"id":"ca-gmail","status":"ACTIVE","toolkit":{"slug":"gmail"}},
					{"id":"ca-old","status":"INACTIVE","toolkit":{"slug":"gmail"}},
					{"id":"ca-linkedin","status":"ACTIVE","toolkit":{"slug":"linkedin"}}
				],
				"next_cursor":"page-two"
			}`)
		case r.Method == http.MethodGet && r.URL.Path == "/connected_accounts" && r.URL.Query().Get("cursor") == "page-two":
			writeJSON(w, http.StatusOK, `{
				"items": [{"id":"ca-outlook","status":"ACTIVE","toolkit":{"slug":"outlook"}}],
				"next_cursor":null
			}`)
		case r.Method == http.MethodPost && r.URL.Path == "/tools/execute/GMAIL_GET_PROFILE":
			assertComposioProfileRequest(t, r, "ca-gmail")
			writeJSON(w, http.StatusOK, `{"data":{"emailAddress":"alice@gmail.com"},"error":null,"successful":true}`)
		default:
			http.Error(w, "unexpected request", http.StatusNotFound)
		}
	})

	c := newTestClient(t, VendorComposio, fieldsFor(VendorComposio), srv.URL, nil)
	got, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []Mailbox{{ID: "ca-gmail", Email: "alice@gmail.com", Domain: "gmail.com", Provider: ProviderGoogle, Status: "ACTIVE"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %#v, want %#v", got, want)
	}

	requests := srv.requests()
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(requests))
	}
	for _, req := range requests {
		if req.Header.Get("X-Api-Key") != testKey {
			t.Errorf("%s %s: x-api-key = %q", req.Method, req.Path, req.Header.Get("X-Api-Key"))
		}
		if req.Header.Get("Authorization") != "" {
			t.Errorf("%s %s: unexpected Authorization header", req.Method, req.Path)
		}
		if strings.Contains(req.Path, testKey) || strings.Contains(req.Body, testKey) {
			t.Errorf("%s %s: API key leaked outside the auth header", req.Method, req.Path)
		}
		for _, values := range req.Query {
			if strings.Contains(strings.Join(values, ""), testKey) {
				t.Errorf("%s %s: API key leaked in query", req.Method, req.Path)
			}
		}
	}
	if requests[0].q("limit") == "" || requests[0].q("account_type") != "ALL" {
		t.Fatalf("first list query = %v", requests[0].Query)
	}
}

func TestComposioListUsesConnectedAccountDisplayNameWithoutProfileCall(t *testing.T) {
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/connected_accounts" {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, `{
			"items":[{
				"id":"ca-gmail",
				"status":"ACTIVE",
				"toolkit":{"slug":"gmail"},
				"state":{"authScheme":"OAUTH2","val":{"displayName":"alice@gmail.com"}}
			}],
			"next_cursor":null,
			"total_pages":1,
			"current_page":1,
			"total_items":1
		}`)
	})

	c := newTestClient(t, VendorComposio, fieldsFor(VendorComposio), srv.URL, nil)
	got, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []Mailbox{{ID: "ca-gmail", Email: "alice@gmail.com", Domain: "gmail.com", Provider: ProviderGoogle, Status: "ACTIVE"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %#v, want %#v", got, want)
	}
	if requests := srv.requests(); len(requests) != 1 {
		t.Fatalf("requests = %d, want only the connected account list", len(requests))
	}
}

func assertComposioProfileRequest(t *testing.T, r *http.Request, accountID string) {
	t.Helper()
	var body struct {
		ConnectedAccountID string         `json:"connected_account_id"`
		Arguments          map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("decode profile request: %v", err)
	}
	if body.ConnectedAccountID != accountID || body.Arguments["user_id"] != "me" {
		t.Fatalf("profile request = %+v", body)
	}
}

func TestComposioListRejectsMissingItemsWithoutLeakingKey(t *testing.T) {
	for name, body := range map[string]string{
		"missing items": `{}`,
		"malformed":     `{`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, body)
			})
			c := newTestClient(t, VendorComposio, fieldsFor(VendorComposio), srv.URL, nil)
			_, err := c.List(context.Background())
			if err == nil {
				t.Fatal("List succeeded")
			}
			if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), srv.URL) {
				t.Fatalf("error leaks a key or URL: %v", err)
			}
		})
	}
}

func TestComposioCredentialsAreNotExported(t *testing.T) {
	c, err := New(VendorComposio, fieldsFor(VendorComposio))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.Credentials(context.Background(), Mailbox{ID: "ca-1"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Credentials error = %v, want ErrUnsupported", err)
	}
}

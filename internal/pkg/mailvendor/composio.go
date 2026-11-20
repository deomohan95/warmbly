package mailvendor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
)

const (
	composioBaseURL      = "https://backend.composio.dev/api/v3.1"
	composioPageSize     = 100
	composioGmailProfile = "GMAIL_GET_PROFILE"
)

type composio struct {
	t *transport
}

func newComposio(vals map[string]string, o options) *composio {
	auth := func(h http.Header) { h.Set("x-api-key", vals[FieldAPIKey]) }
	return &composio{t: newTransport(VendorComposio, composioBaseURL, o, auth, 0)}
}

func (c *composio) Vendor() string { return VendorComposio }

// Verify uses the cheapest authenticated list request. A project with no mail
// connections is still a valid connection.
func (c *composio) Verify(ctx context.Context) error {
	q := url.Values{"limit": {"1"}}
	var raw json.RawMessage
	return c.t.do(ctx, call{method: http.MethodGet, path: "/connected_accounts", query: q}, &raw)
}

type composioAccount struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Toolkit struct {
		Slug string `json:"slug"`
	} `json:"toolkit"`
	State struct {
		Val struct {
			DisplayName string `json:"displayName"`
		} `json:"val"`
	} `json:"state"`
}

func (c *composio) List(ctx context.Context) ([]Mailbox, error) {
	var out []Mailbox
	var profileErr error
	cursor := ""
	seenCursors := map[string]bool{}
	for page := 0; page < maxPages; page++ {
		q := url.Values{
			"limit":        {strconv.Itoa(composioPageSize)},
			"statuses":     {"ACTIVE"},
			"account_type": {"ALL"},
		}
		q.Add("toolkit_slugs", "gmail")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Items      *[]composioAccount `json:"items"`
			NextCursor *string            `json:"next_cursor"`
		}
		if err := c.t.do(ctx, call{method: http.MethodGet, path: "/connected_accounts", query: q}, &res); err != nil {
			return nil, err
		}
		if res.Items == nil {
			return nil, vendorErr(VendorComposio, http.StatusOK, "malformed response", nil)
		}
		for _, account := range *res.Items {
			provider, action := composioProvider(account)
			if provider == "" {
				continue
			}
			mailbox, ok := composioMailbox(account, provider)
			if !ok {
				var err error
				mailbox, err = c.profile(ctx, account, provider, action)
				if err != nil {
					profileErr = err
					continue
				}
			}
			out = append(out, mailbox)
			if len(out) >= MaxMailboxes {
				return out, nil
			}
		}
		if res.NextCursor == nil || *res.NextCursor == "" {
			break
		}
		cursor = *res.NextCursor
		if seenCursors[cursor] {
			return nil, vendorErr(VendorComposio, http.StatusOK, "pagination repeated a cursor", nil)
		}
		seenCursors[cursor] = true
	}
	if len(out) == 0 && profileErr != nil {
		return nil, profileErr
	}
	return out, nil
}

func composioMailbox(account composioAccount, provider string) (Mailbox, bool) {
	email := strings.TrimSpace(account.State.Val.DisplayName)
	parsed, err := mail.ParseAddress(email)
	if err != nil || !strings.EqualFold(parsed.Address, email) {
		return Mailbox{}, false
	}
	return Mailbox{
		ID: account.ID, Email: parsed.Address, Domain: domainOf(parsed.Address), Provider: provider, Status: account.Status,
	}, true
}

func composioProvider(account composioAccount) (provider, profileAction string) {
	if !strings.EqualFold(account.Status, "ACTIVE") || account.ID == "" {
		return "", ""
	}
	switch strings.ToLower(account.Toolkit.Slug) {
	case "gmail":
		return ProviderGoogle, composioGmailProfile
	default:
		return "", ""
	}
}

func (c *composio) profile(ctx context.Context, account composioAccount, provider, action string) (Mailbox, error) {
	body := map[string]any{
		"connected_account_id": account.ID,
		"version":              "latest",
		"arguments":            map[string]any{"user_id": "me"},
	}
	var res struct {
		Data       json.RawMessage `json:"data"`
		Successful bool            `json:"successful"`
	}
	path := "/tools/execute/" + url.PathEscape(action)
	if err := c.t.do(ctx, call{method: http.MethodPost, path: path, body: body}, &res); err != nil {
		return Mailbox{}, err
	}
	if !res.Successful {
		return Mailbox{}, vendorErr(VendorComposio, http.StatusOK, "profile request failed", nil)
	}
	data, err := composioObject(res.Data)
	if err != nil {
		return Mailbox{}, vendorErr(VendorComposio, http.StatusOK, "malformed profile response", nil)
	}
	email := firstMapString(data, "emailAddress", "mail", "userPrincipalName", "email")
	parsed, err := mail.ParseAddress(email)
	if err != nil || !strings.EqualFold(parsed.Address, strings.TrimSpace(email)) {
		return Mailbox{}, vendorErr(VendorComposio, http.StatusOK, "profile has no valid mailbox address", nil)
	}
	first, last := splitDisplayName(firstMapString(data, "displayName", "name"))
	return Mailbox{
		ID:        account.ID,
		Email:     parsed.Address,
		FirstName: first,
		LastName:  last,
		Domain:    domainOf(parsed.Address),
		Provider:  provider,
		Status:    account.Status,
	}, nil
}

func composioObject(raw json.RawMessage) (map[string]any, error) {
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err == nil && out != nil {
		if nested, ok := out["data"].(map[string]any); ok {
			return nested, nil
		}
		return out, nil
	}
	var encoded string
	if err := json.Unmarshal(raw, &encoded); err != nil || json.Unmarshal([]byte(encoded), &out) != nil || out == nil {
		return nil, fmt.Errorf("invalid object")
	}
	return out, nil
}

func firstMapString(data map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := data[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	if profile, ok := data["profile"].(map[string]any); ok {
		return firstMapString(profile, keys...)
	}
	return ""
}

func splitDisplayName(name string) (string, string) {
	parts := strings.Fields(name)
	if len(parts) == 0 {
		return "", ""
	}
	if len(parts) == 1 {
		return parts[0], ""
	}
	return parts[0], strings.Join(parts[1:], " ")
}

func (c *composio) Credentials(context.Context, Mailbox) (Credentials, error) {
	return Credentials{}, vendorErr(VendorComposio, 0, "OAuth grants stay in Composio", ErrUnsupported)
}

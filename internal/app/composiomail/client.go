package composiomail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	composioAPIBaseURL       = "https://backend.composio.dev/api/v3.1"
	maxProviderResponseBytes = 1 << 20
	maxRetryAfterSeconds     = 300
)

var ErrResponseTooLarge = errors.New("composio response too large")

type ProviderError struct {
	Status     int
	RetryAfter int
	Message    string
}

func (e *ProviderError) Error() string { return fmt.Sprintf("composio provider status %d", e.Status) }

type httpExecutor struct {
	baseURL string
	client  *http.Client
	users   sync.Map
}

func newHTTPExecutor(baseURL string, client *http.Client) *httpExecutor {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &httpExecutor{baseURL: strings.TrimRight(baseURL, "/"), client: client}
}

func (e *httpExecutor) Execute(ctx context.Context, key, account, action string, arguments map[string]any) (json.RawMessage, error) {
	userID, err := e.connectedAccountUser(ctx, key, account)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{
		"connected_account_id": account,
		"entity_id":            userID,
		"version":              "latest",
		"arguments":            arguments,
	})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/tools/execute/"+url.PathEscape(action), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("x-api-key", key)
	request.Header.Set("User-Agent", "warmbly-control-plane/composio-mail")
	response, err := e.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxProviderResponseBytes {
		return nil, ErrResponseTooLarge
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &ProviderError{Status: response.StatusCode, RetryAfter: retryAfter(response.Header.Get("Retry-After")), Message: boundedProviderMessage(raw)}
	}
	var envelope struct {
		Successful bool            `json:"successful"`
		Data       json.RawMessage `json:"data"`
		Error      string          `json:"error"`
		Message    string          `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	if !envelope.Successful {
		message := envelope.Error
		if message == "" {
			message = envelope.Message
		}
		return nil, &ProviderError{Status: http.StatusBadGateway, Message: truncate(message, 512)}
	}
	if len(envelope.Data) == 0 {
		envelope.Data = json.RawMessage(`null`)
	}
	return envelope.Data, nil
}

func (e *httpExecutor) connectedAccountUser(ctx context.Context, key, account string) (string, error) {
	if cached, ok := e.users.Load(account); ok {
		return cached.(string), nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, e.baseURL+"/connected_accounts/"+url.PathEscape(account), nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("x-api-key", key)
	request.Header.Set("User-Agent", "warmbly-control-plane/composio-mail")
	response, err := e.client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxProviderResponseBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxProviderResponseBytes {
		return "", ErrResponseTooLarge
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", &ProviderError{Status: response.StatusCode, RetryAfter: retryAfter(response.Header.Get("Retry-After")), Message: boundedProviderMessage(raw)}
	}
	var connected struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal(raw, &connected) != nil || strings.TrimSpace(connected.UserID) == "" {
		return "", errors.New("composio connected account user id missing")
	}
	userID := strings.TrimSpace(connected.UserID)
	e.users.Store(account, userID)
	return userID, nil
}

func retryAfter(raw string) int {
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds < 1 {
		return 1
	}
	return min(seconds, maxRetryAfterSeconds)
}

func boundedProviderMessage(raw []byte) string {
	var body struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil {
		if body.Message != "" {
			return truncate(body.Message, 512)
		}
		return truncate(body.Error, 512)
	}
	return ""
}

func truncate(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) > max {
		return value[:max]
	}
	return value
}

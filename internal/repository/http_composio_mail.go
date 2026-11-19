package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/pkg/nodeauth"
)

const maxComposioBrokerResponseBytes = 2 << 20

var ErrComposioBrokerResponseTooLarge = errors.New("composio mail broker response too large")

// ComposioMailClient is the worker-side, credential-free mail transport.
type ComposioMailClient interface {
	Send(context.Context, uuid.UUID, bool, map[string]any) (*models.ComposioMailResponse, error)
	SearchWarmup(context.Context, uuid.UUID, map[string]any) (*models.ComposioMailResponse, error)
	Act(context.Context, uuid.UUID, models.ComposioMailOperation, map[string]any) (*models.ComposioMailResponse, error)
	VerifyRemoval(context.Context, uuid.UUID, map[string]any) (bool, error)
}

// ComposioMailRefused is a bounded error returned by the control plane.
type ComposioMailRefused struct {
	Status     int
	Code       string
	Message    string
	RetryAfter int
}

func (e *ComposioMailRefused) Error() string {
	return fmt.Sprintf("composio mail broker refused request (%d, %s)", e.Status, e.Code)
}

type httpComposioMailClient struct {
	baseURL string
	token   string
	client  *http.Client
}

func NewHTTPComposioMailClient(baseURL, token string) (ComposioMailClient, error) {
	if strings.TrimSpace(baseURL) == "" {
		return nil, errors.New("composio_mail.http: baseURL is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("composio_mail.http: token is required")
	}
	return &httpComposioMailClient{
		baseURL: strings.TrimRight(baseURL, "/"), token: token,
		client: newControlPlaneClient(35 * time.Second),
	}, nil
}

func (c *httpComposioMailClient) Send(ctx context.Context, mailboxID uuid.UUID, reply bool, arguments map[string]any) (*models.ComposioMailResponse, error) {
	operation := models.ComposioMailSend
	if reply {
		operation = models.ComposioMailReply
	}
	return c.execute(ctx, mailboxID, models.ComposioMailRequest{Operation: operation, Arguments: arguments})
}

func (c *httpComposioMailClient) SearchWarmup(ctx context.Context, mailboxID uuid.UUID, arguments map[string]any) (*models.ComposioMailResponse, error) {
	return c.execute(ctx, mailboxID, models.ComposioMailRequest{Operation: models.ComposioMailSearchWarmup, Arguments: arguments})
}

func (c *httpComposioMailClient) Act(ctx context.Context, mailboxID uuid.UUID, operation models.ComposioMailOperation, arguments map[string]any) (*models.ComposioMailResponse, error) {
	switch operation {
	case models.ComposioMailMarkRead, models.ComposioMailStar, models.ComposioMailImportant, models.ComposioMailRescue, models.ComposioMailDelete:
		return c.execute(ctx, mailboxID, models.ComposioMailRequest{Operation: operation, Arguments: arguments})
	default:
		return nil, errors.New("composio_mail.http: unsupported action")
	}
}

func (c *httpComposioMailClient) VerifyRemoval(ctx context.Context, mailboxID uuid.UUID, arguments map[string]any) (bool, error) {
	_, err := c.execute(ctx, mailboxID, models.ComposioMailRequest{Operation: models.ComposioMailVerifyRemoval, Arguments: arguments})
	var refused *ComposioMailRefused
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		return true, nil
	}
	return false, err
}

func (c *httpComposioMailClient) execute(ctx context.Context, mailboxID uuid.UUID, in models.ComposioMailRequest) (*models.ComposioMailResponse, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	endpoint := c.baseURL + "/api/v1/internal/composio/mailboxes/" + mailboxID.String() + "/action"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	nodeauth.Authorize(request, c.token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "warmbly-worker/composio-mail")
	response, err := c.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxComposioBrokerResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxComposioBrokerResponseBytes {
		return nil, ErrComposioBrokerResponseTooLarge
	}
	if response.StatusCode != http.StatusOK {
		var envelope struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		_ = json.Unmarshal(body, &envelope)
		if envelope.Message == "" {
			envelope.Message = envelope.Error
		}
		return nil, &ComposioMailRefused{
			Status: response.StatusCode, Code: envelope.Code, Message: truncateBrokerText(envelope.Message, 512),
			RetryAfter: retryAfterSeconds(response.Header.Get("Retry-After")),
		}
	}
	var out models.ComposioMailResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func retryAfterSeconds(value string) int {
	var seconds int
	_, _ = fmt.Sscan(strings.TrimSpace(value), &seconds)
	if seconds < 0 {
		return 0
	}
	return seconds
}

func truncateBrokerText(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) > max {
		return value[:max]
	}
	return value
}

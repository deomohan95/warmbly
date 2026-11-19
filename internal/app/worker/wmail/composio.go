package wmail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/repository"
)

func (w *WMail) sendViaComposio(ctx context.Context, req *SendRequest, bodyHTML string) *SendResult {
	result := &SendResult{SentAt: time.Now()}
	if !req.IsWarmup {
		result.Error = errx.MError(errx.MailErrorCritical, errx.MailErrorCodeUnsupported,
			"Composio mailboxes are warmup-only", errx.MailErrorResolveMethodNone)
		return result
	}
	if w.ComposioData == nil || w.ComposioData.Client == nil {
		result.Error = errx.MError(errx.MailErrorCritical, errx.MailErrorCodeAuthenticationFailed,
			"Composio mail broker is not available", errx.MailErrorResolveMethodReload)
		return result
	}

	parent := parentReference(req)
	reply := composioReplyHandle(w.EmailType, parent) != ""
	args := composioSendArguments(w.EmailType, req, bodyHTML, parent, reply)
	response, err := w.ComposioData.Client.Send(ctx, w.ID, reply, args)
	if err != nil {
		result.Error = composioMailError(err)
		return result
	}

	result.Success = true
	result.MessageID = req.MessageID
	if response != nil {
		result.MessageID, result.ProviderMsgID, result.ThreadID = normalizeComposioSend(response.Data, result.MessageID)
	}
	return result
}

func composioReplyHandle(provider models.InboxProvider, parent *models.EmailMessageData) string {
	if parent == nil {
		return ""
	}
	// The targeted poller records Gmail's thread id and Outlook's provider
	// message id in this warmup-only handle. Both reply tools need that
	// provider handle; an RFC Message-ID by itself is not accepted by either.
	switch provider {
	case models.InboxProviderGoogle, models.InboxProviderOutlook:
		return strings.TrimSpace(parent.ThreadID)
	default:
		return ""
	}
}

func composioSendArguments(provider models.InboxProvider, req *SendRequest, bodyHTML string, parent *models.EmailMessageData, reply bool) map[string]any {
	body, html := req.BodyPlain, false
	if bodyHTML != "" {
		body, html = bodyHTML, true
	}
	args := map[string]any{"user_id": "me"}
	switch provider {
	case models.InboxProviderGoogle:
		if len(req.To) > 0 {
			args["recipient_email"] = req.To[0]
			if len(req.To) > 1 {
				args["extra_recipients"] = req.To[1:]
			}
		}
		args["cc"], args["bcc"] = req.Cc, req.Bcc
		if reply {
			args["message_body"] = body
			args["thread_id"] = composioReplyHandle(provider, parent)
		} else {
			args["body"], args["subject"] = body, req.Subject
		}
		args["is_html"] = html
	case models.InboxProviderOutlook:
		if len(req.To) > 0 {
			args["to_email"] = req.To[0]
		}
		args["cc_emails"], args["bcc_emails"] = req.Cc, req.Bcc
		if reply {
			args["comment"] = body
			args["message_id"] = composioReplyHandle(provider, parent)
		} else {
			args["body"], args["subject"] = body, req.Subject
		}
		args["is_html"] = html
		args["save_to_sent_items"] = true
	}
	return args
}

func normalizeComposioSend(raw json.RawMessage, fallback string) (messageID, providerID, threadID string) {
	messageID = fallback
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return
	}
	flat := map[string]string{}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for key, child := range x {
				if text, ok := child.(string); ok && text != "" {
					if _, exists := flat[key]; !exists {
						flat[key] = text
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(value)
	first := func(keys ...string) string {
		for _, key := range keys {
			if flat[key] != "" {
				return flat[key]
			}
		}
		return ""
	}
	if stamped := first("rfc_message_id", "internetMessageId", "internet_message_id"); stamped != "" {
		messageID = stamped
	}
	providerID = first("id", "message_id", "messageId")
	threadID = first("threadId", "thread_id", "conversationId", "conversation_id")
	return
}

func composioMailError(err error) *errx.MailError {
	var refused *repository.ComposioMailRefused
	if errors.As(err, &refused) {
		switch refused.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return errx.MError(errx.MailErrorCritical, errx.MailErrorCodeAuthenticationFailed,
				"Composio connection needs attention", errx.MailErrorResolveMethodReload)
		case http.StatusTooManyRequests:
			out := errx.MError(errx.MailErrorWarning, errx.MailErrorCodeSendingTooFast,
				"Composio is rate limiting mail actions", errx.MailErrorResolveMethodRetry)
			out.RetryAfter = time.Duration(refused.RetryAfter) * time.Second
			return out
		}
	}
	message := strings.TrimSpace(err.Error())
	if message == "" {
		message = "Composio mail broker is unavailable"
	}
	return errx.MError(errx.MailErrorWarning, errx.MailErrorCodeServerUnreachable, message, errx.MailErrorResolveMethodRetry)
}

package wmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/warmbly/warmbly/internal/config"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/pkg/mailhdr"
	"github.com/warmbly/warmbly/internal/repository"
)

func (w *WMail) sendViaComposio(ctx context.Context, req *SendRequest, bodyHTML string) *SendResult {
	result := &SendResult{SentAt: time.Now()}
	if !req.IsWarmup {
		result.Error = errx.MError(errx.MailErrorCritical, errx.MailErrorCodeUnsupported,
			"Composio mailboxes are warmup-only", errx.MailErrorResolveMethodNone)
		return result
	}
	if w.EmailType != models.InboxProviderGoogle || w.ComposioData == nil || w.ComposioData.Client == nil {
		result.Error = errx.MError(errx.MailErrorCritical, errx.MailErrorCodeAuthenticationFailed,
			"Composio Gmail broker is not available", errx.MailErrorResolveMethodReload)
		return result
	}
	parent := parentReference(req)
	reply := parent != nil && strings.TrimSpace(parent.ThreadID) != ""
	response, err := w.ComposioData.Client.Send(ctx, w.ID, reply, composioSendArguments(req, bodyHTML, parent, reply))
	if err != nil {
		result.Error = composioMailError(err)
		return result
	}
	result.Success = true
	if response != nil {
		result.MessageID, result.ProviderMsgID, result.ThreadID = normalizeComposioSend(response.Data)
	}
	return result
}

func composioSendArguments(req *SendRequest, bodyHTML string, parent *models.EmailMessageData, reply bool) map[string]any {
	body, html := req.BodyPlain, false
	if bodyHTML != "" {
		body, html = bodyHTML, true
	}
	args := map[string]any{"user_id": "me", "cc": req.Cc, "bcc": req.Bcc, "is_html": html, "include_signature": false}
	if len(req.To) > 0 {
		args["recipient_email"] = req.To[0]
		if len(req.To) > 1 {
			args["extra_recipients"] = req.To[1:]
		}
	}
	if reply {
		args["message_body"] = body
		args["thread_id"] = parent.ThreadID
		args["internal_id"] = parent.ID.String()
	} else {
		args["body"], args["subject"] = body, req.Subject
	}
	return args
}

func normalizeComposioSend(raw json.RawMessage) (messageID, providerID, threadID string) {
	var data struct {
		ID           string `json:"id"`
		MessageID    string `json:"messageId"`
		ThreadID     string `json:"threadId"`
		RFCMessageID string `json:"rfc_message_id"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return "", "", ""
	}
	return strings.TrimSpace(data.RFCMessageID), firstNonempty(data.ID, data.MessageID), strings.TrimSpace(data.ThreadID)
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

const (
	composioPollLimit    = 50
	composioMaxPages     = 20
	composioPollInterval = 2 * time.Minute
	composioPollOverlap  = 5 * time.Minute
	composioPollLookback = 30 * time.Minute
)

func (w *WMail) StartComposioWarmupPoller(ctx context.Context) {
	since := time.Now().Add(-composioPollLookback)
	failures := 0
	for {
		started := time.Now()
		err := w.PollComposioWarmup(ctx, since)
		delay := composioPollInterval
		if err == nil {
			since = started.Add(-composioPollOverlap)
			failures = 0
		} else {
			failures++
			delay = composioPollBackoff(err, failures)
			log.Warn().Err(err).Str("email_id", w.ID.String()).Dur("retry_in", delay).Msg("Composio Gmail warmup poll failed")
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func composioPollBackoff(err error, failures int) time.Duration {
	var refused *repository.ComposioMailRefused
	if errors.As(err, &refused) && refused.RetryAfter > 0 {
		return time.Duration(refused.RetryAfter) * time.Second
	}
	if failures < 1 {
		failures = 1
	}
	return min(time.Duration(failures)*time.Minute, 15*time.Minute)
}

func (w *WMail) PollComposioWarmup(ctx context.Context, since time.Time) error {
	if w.EmailType != models.InboxProviderGoogle || w.ComposioData == nil || w.ComposioData.Client == nil {
		return errors.New("Composio Gmail warmup broker is unavailable")
	}
	arguments := composioSearchArguments(since)
	for page := 0; page < composioMaxPages; page++ {
		response, err := w.ComposioData.Client.SearchWarmup(ctx, w.ID, arguments)
		if err != nil {
			return err
		}
		if response == nil {
			return nil
		}
		messages, next, err := normalizeComposioMessages(response.Data)
		if err != nil {
			return err
		}
		for _, msg := range messages {
			if msg.GmailID == "" || !mailhdr.ValidMessageID(msg.MessageID) || len(msg.From) == 0 || strings.TrimSpace(msg.Subject) == "" {
				continue
			}
			known, err := w.EmailMessageMapRepository.Get(ctx, w.UserID, w.ID, msg.GmailID)
			if err != nil {
				return err
			}
			if known != nil {
				continue
			}
			token, err := w.ComposioData.Client.MatchWarmup(ctx, w.ID, map[string]any{
				"sender": firstAddress(msg.From), "message_id": msg.MessageID, "subject": msg.Subject,
			})
			if err != nil {
				return err
			}
			if token == "" {
				continue
			}
			msg.Flags = append(msg.Flags, config.WarmupVerifyHeader+":"+token)
			if err := w.composioStore(ctx, msg); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		arguments["page_token"] = next
	}
	return errors.New("Composio Gmail warmup pagination exceeded limit")
}

func composioSearchArguments(since time.Time) map[string]any {
	return map[string]any{
		"user_id": "me", "query": fmt.Sprintf("after:%d -in:trash", since.UTC().Unix()),
		"max_results": composioPollLimit, "include_payload": true, "include_spam_trash": true, "verbose": true,
	}
}

func firstAddress(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func (w *WMail) composioStore(ctx context.Context, msg *models.EmailMessageData) error {
	msg.ID = uuid.New()
	now := time.Now()
	data := &models.EmailMessageStoreData{
		ID: msg.ID, EmailID: w.ID, Folder: msg.Folder, ProviderFolder: msg.Folder,
		ThreadID: msg.ThreadID, MessageID: msg.MessageID, GmailID: msg.GmailID,
		Flags: msg.Flags, FromAddr: msg.From, ToAddr: msg.To, Subject: msg.Subject,
		InternalDate: msg.InternalDate, SentDate: msg.Date, Seen: models.SeenFromFlags(msg.Flags),
		UpdatedAt: now, CreatedAt: now,
	}
	return w.storeNew(ctx, msg, data, msg.GmailID)
}

type composioGmailPage struct {
	Messages []struct {
		MessageID        string   `json:"messageId"`
		ThreadID         string   `json:"threadId"`
		Sender           string   `json:"sender"`
		Subject          string   `json:"subject"`
		MessageTimestamp string   `json:"messageTimestamp"`
		LabelIDs         []string `json:"labelIds"`
		Payload          struct {
			Headers []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"headers"`
		} `json:"payload"`
	} `json:"messages"`
	NextPageToken string `json:"nextPageToken"`
}

func normalizeComposioMessages(raw json.RawMessage) ([]*models.EmailMessageData, string, error) {
	var page composioGmailPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, "", err
	}
	out := make([]*models.EmailMessageData, 0, len(page.Messages))
	for _, item := range page.Messages {
		headers := map[string]string{}
		for _, header := range item.Payload.Headers {
			name := strings.ToLower(strings.TrimSpace(header.Name))
			value := header.Value
			if name != "message-id" {
				value = strings.TrimSpace(value)
			}
			headers[name] = value
		}
		providerID := strings.TrimSpace(item.MessageID)
		if providerID == "" {
			continue
		}
		from := composioAddressText(firstNonempty(item.Sender, headers["from"]))
		date := composioTime(firstNonempty(item.MessageTimestamp, headers["date"]))
		flags, _ := translateGmailLabels(item.LabelIDs, true)
		if !containsFold(item.LabelIDs, "UNREAD") {
			flags = append(flags, models.FlagSeen)
		}
		out = append(out, &models.EmailMessageData{
			GmailID: providerID, MessageID: headers["message-id"], ThreadID: strings.TrimSpace(item.ThreadID),
			From: from, To: composioAddressText(headers["to"]), Subject: firstNonempty(item.Subject, headers["subject"]),
			InternalDate: date, Date: date, Folder: composioFolder(item.LabelIDs), Flags: flags,
		})
	}
	return out, strings.TrimSpace(page.NextPageToken), nil
}

func composioFolder(labels []string) string {
	switch {
	case containsFold(labels, "TRASH"):
		return models.FolderTrash
	case containsFold(labels, "SPAM"):
		return models.FolderSpam
	case containsFold(labels, "SENT"):
		return models.FolderSent
	case containsFold(labels, "INBOX"):
		return models.FolderInbox
	default:
		return models.FolderArchive
	}
}

func composioAddressText(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	addresses, err := mail.ParseAddressList(value)
	if err != nil {
		return []string{value}
	}
	out := make([]string, 0, len(addresses))
	for _, address := range addresses {
		out = append(out, address.Address)
	}
	return out
}

func composioTime(value string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC1123Z, time.RFC1123} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Now().UTC()
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func containsFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}

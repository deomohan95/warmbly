package wmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/warmbly/warmbly/internal/config"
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

const composioPollLimit = 50

const (
	composioPollInterval = 2 * time.Minute
	composioPollOverlap  = 5 * time.Minute
	composioPollLookback = 30 * time.Minute
)

// StartComposioWarmupPoller runs the mailbox's targeted reader until removal.
// A failed pass keeps the same window; successful passes advance with overlap.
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
			log.Warn().Err(err).Str("email_id", w.ID.String()).Dur("retry_in", delay).Msg("Composio warmup poll failed")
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

// PollComposioWarmup reads one small overlapping window and admits only
// messages with enough delivery evidence for the consumer's existing warmup
// verifier. Provider-id deduplication makes the overlap harmless.
func (w *WMail) PollComposioWarmup(ctx context.Context, since time.Time) error {
	if w.ComposioData == nil || w.ComposioData.Client == nil {
		return errors.New("composio warmup broker is unavailable")
	}
	arguments := composioSearchArguments(w.EmailType, since)
	response, err := w.ComposioData.Client.SearchWarmup(ctx, w.ID, arguments)
	if err != nil {
		return err
	}
	if response == nil {
		return nil
	}
	messages, err := normalizeComposioMessages(w.EmailType, response.Data)
	if err != nil {
		return err
	}
	for _, msg := range messages {
		if msg.GmailID == "" || msg.MessageID == "" || len(msg.From) == 0 || strings.TrimSpace(msg.Subject) == "" {
			continue
		}
		known, err := w.EmailMessageMapRepository.Get(ctx, w.UserID, w.ID, msg.GmailID)
		if err != nil {
			return err
		}
		if known != nil {
			continue
		}
		if err := w.composioStore(ctx, msg); err != nil {
			return err
		}
	}
	return nil
}

func composioSearchArguments(provider models.InboxProvider, since time.Time) map[string]any {
	since = since.UTC()
	if provider == models.InboxProviderGoogle {
		return map[string]any{
			"user_id": "me", "query": fmt.Sprintf("after:%d -in:trash", since.Unix()),
			"max_results": composioPollLimit, "include_payload": true, "include_spam_trash": true,
		}
	}
	return map[string]any{
		"query":       fmt.Sprintf("receivedDateTime ge %s", since.Format(time.RFC3339)),
		"max_results": composioPollLimit,
	}
}

func (w *WMail) composioStore(ctx context.Context, msg *models.EmailMessageData) error {
	msg.ID = uuid.New()
	now := time.Now()
	data := &models.EmailMessageStoreData{
		ID: msg.ID, EmailID: w.ID, Folder: msg.Folder, ProviderFolder: msg.Folder,
		ThreadID: msg.ThreadID, MessageID: msg.MessageID, GmailID: msg.GmailID, ParentID: msg.ParentID,
		Flags: msg.Flags, BCC: msg.BCC, CC: msg.CC, FromAddr: msg.From, InReplyTo: msg.InReplyTo,
		ReplyTo: msg.ReplyTo, ToAddr: msg.To, Subject: msg.Subject, Size: msg.Size,
		InternalDate: msg.InternalDate, SentDate: msg.Date, Snippet: msg.Snippet,
		BodyText: SearchText(msg.BodyPlain, msg.BodyHTML), Seen: models.SeenFromFlags(msg.Flags),
		UpdatedAt: now, CreatedAt: now,
	}
	return w.storeNew(ctx, msg, data, msg.GmailID)
}

func normalizeComposioMessages(provider models.InboxProvider, raw json.RawMessage) ([]*models.EmailMessageData, error) {
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	objects := composioMessageObjects(root)
	out := make([]*models.EmailMessageData, 0, len(objects))
	for _, object := range objects {
		if msg := normalizeComposioMessage(provider, object); msg != nil {
			out = append(out, msg)
		}
	}
	return out, nil
}

func composioMessageObjects(root any) []map[string]any {
	var out []map[string]any
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				if object, ok := item.(map[string]any); ok && composioLooksLikeMessage(object) {
					out = append(out, object)
				} else {
					walk(item)
				}
			}
		case map[string]any:
			if composioLooksLikeMessage(value) {
				out = append(out, value)
				return
			}
			for _, key := range []string{"messages", "value", "items", "results", "data", "response_data"} {
				if child, ok := value[key]; ok {
					walk(child)
				}
			}
		}
	}
	walk(root)
	return out
}

func composioLooksLikeMessage(object map[string]any) bool {
	return composioString(object, "id", "messageId", "message_id") != "" &&
		(object["payload"] != nil || object["subject"] != nil || object["internetMessageId"] != nil || object["from"] != nil)
}

func normalizeComposioMessage(provider models.InboxProvider, object map[string]any) *models.EmailMessageData {
	headers := composioHeaders(object)
	providerID := composioString(object, "id", "messageId", "message_id")
	if providerID == "" {
		return nil
	}
	messageID := firstNonempty(composioString(object, "rfc_message_id", "internetMessageId", "internet_message_id"), headers["message-id"])
	threadID := composioString(object, "threadId", "thread_id", "conversationId", "conversation_id")
	if provider == models.InboxProviderOutlook {
		// OUTLOOK_REPLY_EMAIL needs the provider message id, not conversationId.
		threadID = providerID
	}
	labels := composioStrings(object["labelIds"])
	if len(labels) == 0 {
		labels = composioStrings(object["label_ids"])
	}
	flags := composioFlags(provider, object, labels)
	if token := firstNonempty(headers[strings.ToLower(config.WarmupVerifyHeader)], headers["x-warmbly-token"]); token != "" {
		flags = append(flags, config.WarmupVerifyHeader+":"+token)
	}
	bodyPlain, bodyHTML := composioBody(object)
	date := composioTime(firstNonempty(composioString(object, "internalDate", "internal_date", "receivedDateTime", "received_date_time", "date"), headers["date"]))
	from := composioAddresses(object["from"])
	if len(from) == 0 {
		from = composioAddressText(headers["from"])
	}
	to := composioAddresses(firstValue(object, "toRecipients", "to_recipients", "to"))
	if len(to) == 0 {
		to = composioAddressText(headers["to"])
	}
	cc := composioAddresses(firstValue(object, "ccRecipients", "cc_recipients", "cc"))
	if len(cc) == 0 {
		cc = composioAddressText(headers["cc"])
	}
	return &models.EmailMessageData{
		GmailID: providerID, MessageID: messageID, ThreadID: threadID,
		ParentID: headers["in-reply-to"], InReplyTo: composioMessageIDs(headers["in-reply-to"]),
		From: from, To: to, CC: cc, ReplyTo: composioAddressText(headers["reply-to"]),
		Subject: firstNonempty(composioString(object, "subject"), headers["subject"]),
		Snippet: composioString(object, "snippet", "bodyPreview", "body_preview"), BodyPlain: bodyPlain, BodyHTML: bodyHTML,
		InternalDate: date, Date: date, Folder: composioFolder(provider, object, labels), Flags: flags,
	}
}

func composioHeaders(object map[string]any) map[string]string {
	out := map[string]string{}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if name, ok := value["name"].(string); ok {
				if text, ok := value["value"].(string); ok {
					out[strings.ToLower(strings.TrimSpace(name))] = strings.TrimSpace(text)
				}
			}
			for key, child := range value {
				if strings.EqualFold(key, "headers") || strings.EqualFold(key, "payload") {
					walk(child)
				}
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(object)
	return out
}

func composioBody(object map[string]any) (plain, html string) {
	if body, ok := object["body"].(map[string]any); ok {
		content := composioString(body, "content")
		if strings.EqualFold(composioString(body, "contentType", "content_type"), "html") {
			html = content
		} else {
			plain = content
		}
	}
	var walk func(any, string)
	walk = func(value any, mime string) {
		switch value := value.(type) {
		case map[string]any:
			if current := composioString(value, "mimeType", "mime_type"); current != "" {
				mime = current
			}
			if data := composioString(value, "data"); data != "" {
				if decoded, ok := decodeComposioBody(data); ok {
					if strings.EqualFold(mime, "text/html") {
						html = string(decoded)
					} else if plain == "" {
						plain = string(decoded)
					}
				}
			}
			for key, child := range value {
				if key == "payload" || key == "parts" || key == "body" {
					walk(child, mime)
				}
			}
		case []any:
			for _, child := range value {
				walk(child, mime)
			}
		}
	}
	walk(object, "text/plain")
	return
}

func decodeComposioBody(data string) ([]byte, bool) {
	for _, encoding := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding} {
		if decoded, err := encoding.DecodeString(data); err == nil {
			return decoded, true
		}
	}
	return nil, false
}

func composioFlags(provider models.InboxProvider, object map[string]any, labels []string) []string {
	if provider == models.InboxProviderGoogle {
		flags, _ := translateGmailLabels(labels, true)
		if !containsFold(labels, "UNREAD") {
			flags = append(flags, models.FlagSeen)
		}
		return flags
	}
	var flags []string
	if read, ok := object["isRead"].(bool); ok && read {
		flags = append(flags, models.FlagSeen)
	}
	if strings.EqualFold(composioString(object, "flagStatus", "flag_status"), "flagged") {
		flags = append(flags, models.FlagFlagged)
	}
	return flags
}

func composioFolder(provider models.InboxProvider, object map[string]any, labels []string) string {
	if provider == models.InboxProviderGoogle {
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
	folder := strings.ToLower(composioString(object, "folder", "parentFolderName", "parent_folder_name", "parentFolderId", "parent_folder_id"))
	switch {
	case strings.Contains(folder, "junk") || strings.Contains(folder, "spam"):
		return models.FolderSpam
	case strings.Contains(folder, "deleted") || strings.Contains(folder, "trash"):
		return models.FolderTrash
	case strings.Contains(folder, "sent"):
		return models.FolderSent
	case strings.Contains(folder, "archive"):
		return models.FolderArchive
	default:
		return models.FolderInbox
	}
}

func composioString(object map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := object[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func firstValue(object map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := object[key]; ok {
			return value
		}
	}
	return nil
}

func composioStrings(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func composioAddresses(value any) []string {
	var out []string
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			out = append(out, composioAddressText(value)...)
		case []any:
			for _, child := range value {
				walk(child)
			}
		case map[string]any:
			if address := composioString(value, "address", "email"); address != "" {
				out = append(out, address)
				return
			}
			if child, ok := value["emailAddress"]; ok {
				walk(child)
			}
		}
	}
	walk(value)
	return out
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

func composioMessageIDs(value string) []string {
	var out []string
	for _, field := range strings.Fields(value) {
		if field = strings.TrimSpace(field); field != "" {
			out = append(out, field)
		}
	}
	return out
}

func composioTime(value string) time.Time {
	if millis, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.UnixMilli(millis).UTC()
	}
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

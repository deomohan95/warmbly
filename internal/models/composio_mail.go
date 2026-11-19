package models

import "encoding/json"

// ComposioMailOperation is one mail-only operation the control-plane broker
// permits. It is intentionally not a generic Composio tool slug.
type ComposioMailOperation string

const (
	ComposioMailSend         ComposioMailOperation = "send"
	ComposioMailReply        ComposioMailOperation = "reply"
	ComposioMailSearchWarmup ComposioMailOperation = "search_warmup"
	ComposioMailMatchWarmup  ComposioMailOperation = "match_warmup"
	ComposioMailMarkRead     ComposioMailOperation = "mark_read"
	ComposioMailStar         ComposioMailOperation = "star"
	ComposioMailImportant    ComposioMailOperation = "important"
	ComposioMailRescue       ComposioMailOperation = "rescue"
	ComposioMailDelete       ComposioMailOperation = "delete"
)

// ComposioMailRequest is the worker-to-control-plane wire request. Arguments
// are provider tool arguments, while the operation selects from a fixed map.
type ComposioMailRequest struct {
	Operation ComposioMailOperation `json:"operation"`
	Arguments map[string]any        `json:"arguments,omitempty"`
}

// ComposioMailResponse carries the bounded data object returned by the fixed
// provider tool. Provider normalization is performed by the worker adapter.
type ComposioMailResponse struct {
	Data  json.RawMessage `json:"data,omitempty"`
	Token string          `json:"token,omitempty"`
}

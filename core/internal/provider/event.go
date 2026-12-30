package provider

import (
	"bytes"
	"encoding/json"
	"errors"
)

// Event identifies one completed conversation item. Sequence starts at 1
// and increases by one in callback order within RunID. An application may
// store its own UserMessage at sequence 0. Run never echoes that input.
type Event struct {
	RunID    string
	Sequence uint64
	Item     Item
}

// Item is the typed conversation data, independent of delivery metadata.
// The application can retain items from many runs for history restoration.
type Item interface{ isItem() }

type UserMessage struct {
	ImageDigest ImageDigest `json:"imageDigest,omitempty"`
	Text        string      `json:"text"`
}
type AssistantMessage struct {
	Text string `json:"text"`
}

// ToolCall.ID identifies a request within one run. Use a separate durable
// application operation ID for effects that must survive retry or recovery.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolResult contains only model-safe output. IsError lets the agent
// handle a denial or failed operation and continue. Images follow optional
// text in order. Return stable image buffers and retain originals for replay.
type ToolResult struct {
	Text    string  `json:"text"`
	Images  []Image `json:"images,omitempty"`
	IsError bool    `json:"isError"`
}

// ToolFinished records the outcome before the adapter releases it to the
// runtime. It does not confirm remote receipt. Result.Images is always nil.
// ImageDigest identifies the attachments without storing them in the log.
type ToolFinished struct {
	CallID      string      `json:"callId"`
	Result      ToolResult  `json:"result"`
	ImageDigest ImageDigest `json:"imageDigest,omitempty"`
}

func (SteerMessage) isItem()     {}
func (UserMessage) isItem()      {}
func (AssistantMessage) isItem() {}
func (ToolCall) isItem()         {}
func (ToolFinished) isItem()     {}

// EventKind is the stable discriminator in the JSON event representation.
type EventKind string

const (
	KindSteerMessage     EventKind = "steer_message"
	KindUserMessage      EventKind = "user_message"
	KindAssistantMessage EventKind = "assistant_message"
	KindToolCall         EventKind = "tool_call"
	KindToolFinished     EventKind = "tool_finished"
)

func (e Event) Kind() EventKind {
	switch e.Item.(type) {
	case SteerMessage:
		return KindSteerMessage
	case UserMessage:
		return KindUserMessage
	case AssistantMessage:
		return KindAssistantMessage
	case ToolCall:
		return KindToolCall
	case ToolFinished:
		return KindToolFinished
	default:
		return ""
	}
}

type wireEvent struct {
	RunID    string          `json:"runId"`
	Sequence *uint64         `json:"sequence"`
	Kind     EventKind       `json:"kind"`
	Item     json.RawMessage `json:"item"`
}

var errEvent = errors.New("invalid provider event")

func (e Event) valid() bool {
	if e.RunID == "" || (e.Sequence == 0) != (e.Kind() == KindUserMessage) {
		return false
	}
	switch item := e.Item.(type) {
	case SteerMessage:
		return item.Valid()
	case UserMessage:
		return item.Text != "" && item.ImageDigest.Valid()
	case AssistantMessage:
		return item.Text != ""
	case ToolCall:
		args := bytes.TrimSpace(item.Arguments)
		return item.ID != "" && item.Name != "" && len(args) > 0 && args[0] == '{' && json.Valid(args)
	case ToolFinished:
		return item.CallID != "" && len(item.Result.Images) == 0 && item.ImageDigest.Valid()
	default:
		return false
	}
}

func (e Event) MarshalJSON() ([]byte, error) {
	if !e.valid() {
		return nil, errEvent
	}
	data, err := json.Marshal(e.Item)
	if err != nil {
		return nil, err
	}
	return json.Marshal(wireEvent{RunID: e.RunID, Sequence: &e.Sequence, Kind: e.Kind(), Item: data})
}

// UnmarshalJSON restores the concrete item value. Unknown kinds and missing
// identifiers fail closed. Callers still own schema validation and trust.
func (e *Event) UnmarshalJSON(data []byte) error {
	var w wireEvent
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.Sequence == nil {
		return errEvent
	}
	next := Event{RunID: w.RunID, Sequence: *w.Sequence}
	switch w.Kind {
	case KindSteerMessage:
		var v SteerMessage
		if err := json.Unmarshal(w.Item, &v); err != nil {
			return err
		}
		next.Item = v
	case KindUserMessage:
		var v UserMessage
		if err := json.Unmarshal(w.Item, &v); err != nil {
			return err
		}
		next.Item = v
	case KindAssistantMessage:
		var v AssistantMessage
		if err := json.Unmarshal(w.Item, &v); err != nil {
			return err
		}
		next.Item = v
	case KindToolCall:
		var v ToolCall
		if err := json.Unmarshal(w.Item, &v); err != nil {
			return err
		}
		next.Item = v
	case KindToolFinished:
		var v struct {
			CallID      string
			ImageDigest ImageDigest
			Result      *struct {
				Images  json.RawMessage
				Text    *string
				IsError *bool
			}
		}
		if err := json.Unmarshal(w.Item, &v); err != nil {
			return err
		}
		if v.Result == nil || len(v.Result.Images) != 0 || v.Result.Text == nil || v.Result.IsError == nil {
			return errEvent
		}
		next.Item = ToolFinished{CallID: v.CallID, ImageDigest: v.ImageDigest, Result: ToolResult{Text: *v.Result.Text, IsError: *v.Result.IsError}}
	default:
		return errEvent
	}
	if !next.valid() {
		return errEvent
	}
	*e = next
	return nil
}

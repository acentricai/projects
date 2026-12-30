package provider

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// RunRef is issued by SessionStatus only during a steerable native turn.
// Even if the application reuses RunID, each attempt has a fresh AttemptID.
type RunRef struct{ SessionID, RunID, AttemptID string }

type SteerRequest struct {
	Run       RunRef
	MessageID string // Opaque application key, unique within the attempt.
	Text      string
	Images    []Image     `json:",omitempty"`
	Layout    InputLayout `json:",omitempty"`
}

type SteerState string

const (
	SteerUnsent    SteerState = "unsent"    // This call did not submit input.
	SteerPending   SteerState = "pending"   // A matching submission is in flight.
	SteerAccepted  SteerState = "accepted"  // Native acknowledgment only.
	SteerRecorded  SteerState = "recorded"  // Matched a native user item.
	SteerRejected  SteerState = "rejected"  // Definitive native refusal.
	SteerUncertain SteerState = "uncertain" // Reconcile before retrying.
)

// SteerReceipt identifies the attempt even after restart. The message text
// belongs to the application's mailbox and event log.
type SteerReceipt struct {
	AttemptID string
	MessageID string
	State     SteerState
}

// SteerMessage is a recorded mid-run user input, in event order.
type SteerMessage struct {
	MessageID   string      `json:"messageId"`
	Text        string      `json:"text"`
	ImageDigest ImageDigest `json:"imageDigest,omitempty"`
}

func (m SteerMessage) Valid() bool {
	return m.ImageDigest.Valid() && strings.TrimSpace(m.MessageID) != "" && utf8.ValidString(m.MessageID) && strings.TrimSpace(m.Text) != "" && utf8.ValidString(m.Text)
}

var (
	ErrStaleRun       = errors.New("run attempt is no longer steerable")
	ErrSteerBusy      = errors.New("another steer is awaiting delivery")
	ErrSteerConflict  = errors.New("steer message ID already has different content")
	ErrSteerRejected  = errors.New("native turn rejected steering")
	ErrSteerUncertain = errors.New("steer delivery requires reconciliation")
)

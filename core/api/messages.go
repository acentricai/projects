package api

import (
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

var messageRoutes = []Route{
	// The latest messages, or those ?before= or ?after= a number. With ChangeHeader.
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/messages", For: Browser, Response: Conversation{}},
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/messages", For: Browser, Key: true, Request: SendMessage{}, Response: Message{}},
	{Method: "PUT", Path: "/v1/projects/{project}/members/{member}/read", For: Browser, Request: MarkRead{}},
}

// Conversation is one page of what the owner and a member wrote to each other, and
// the member at the same moment. What an agent thinks or does is not part of it.
//
// Every new message and every change of the member is a Change of the member.
type Conversation struct {
	Member   Member    `json:"member"`
	Messages []Message `json:"messages"` // The oldest first. Up to 50, fewer if they are long.
	More     bool      `json:"more"`     // With "after" there are later ones, otherwise earlier ones.

	// Turns of the member and its subagents that somebody continued without, see
	// StuckTurn. The oldest first. Each belongs to the page with the messages around it.
	// Until there is a later message, "after" returns it again.
	Abandoned []AbandonedTurn `json:"abandoned,omitempty"`
}

// AbandonedTurn explains in the conversation why an answer is missing. Its place is where
// somebody continued without the turn. The agent got the messages of the turn again.
type AbandonedTurn struct {
	Turn     id.Run    `json:"turn"`
	After    int64     `json:"after"` // The number of the message it follows. Zero before the first one.
	At       time.Time `json:"at"`
	Subagent string    `json:"subagent,omitempty"` // As in StuckTurn.
}

type Message struct {
	ID          id.Message   `json:"id"`
	Number      int64        `json:"number"` // Puts messages in order. Later ones have higher numbers.
	From        Sender       `json:"from"`
	Content     string       `json:"content"` // Markdown, if it is from the member.
	SentAt      time.Time    `json:"sent_at"`
	Reply       *Reply       `json:"reply,omitzero"`
	Attachments []Attachment `json:"attachments"`
}

// Sender is one of the two sides of a conversation.
type Sender string

const (
	SenderOwner  Sender = "owner"
	SenderMember Sender = "member"
)

// Reply is the message that another one answers.
type Reply struct {
	Number  int64  `json:"number"`
	Excerpt string `json:"excerpt"` // One line of up to 160 characters.
}

// SendMessage also continues a stopped member and reopens an archived one.
//
// "denied" means that the next choice is not allowed or not offered any more, and
// "invalid" also that an attachment has expired or was sent already. "conflict"
// with Error.Current, a Member, means that the choice is not Change.Before any more.
// "busy" means that it cannot change yet, because it is not known how a turn of the
// member or its subagents ended. In all these cases nothing was sent, and after
// "busy" the same request can be repeated.
type SendMessage struct {
	Content     string          `json:"content"`               // Up to 2 MiB.
	Attachments []id.Attachment `json:"attachments,omitempty"` // Up to 256.
	Change      *ChangeChoice   `json:"change,omitzero"`
}

// ChangeChoice applies to this message and everything after it.
type ChangeChoice struct {
	Before Choice `json:"before"` // What the person saw: Member.Choice.
	Next   Choice `json:"next"`
}

// MarkRead says that the owner has seen the messages up to one from the member. It
// is the same for all devices and never goes back. Any other number is "invalid".
type MarkRead struct {
	Number int64 `json:"number"`
}

package api

import (
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

var memberRoutes = []Route{
	// The Manager first, then the newest first, also archived ones. With ChangeHeader.
	{Method: "GET", Path: "/v1/projects/{project}/members", For: Browser, Response: []Member{}},
	{Method: "POST", Path: "/v1/projects/{project}/members", For: Browser, Key: true, Request: CreateMember{}, Response: Member{}},
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/resume", For: Browser, Response: Member{}},
	// Takes it off the owner's topics, see Member.TopicSince. Repeating it is fine.
	{Method: "DELETE", Path: "/v1/projects/{project}/members/{member}/topic", For: Browser},
	// Continues without a turn of Member.Stuck. "busy" if something of the turn may still
	// run, or if Core is just looking at it. Nothing changes if it is settled by now, so
	// repeating the request is fine.
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/abandon", For: Browser, Request: AbandonTurn{}, Response: Member{}},
	// Prepares the Machine again after a failure, see MemberMachine.Retryable.
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/provision", For: Browser, Key: true, Request: RetrySetup{}, Response: MemberMachine{}},
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/pause", For: Operator, Response: Member{}}, // The only way to stop a Manager.
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}", For: Operator, Response: Member{}},
	{Method: "PATCH", Path: "/v1/projects/{project}/members/{member}", For: Operator, Request: EditMember{}, Response: Member{}},
	// For good, with the Machine and the conversation. "busy" or "conflict" while
	// something of the member runs. Deleting it again is fine.
	{Method: "DELETE", Path: "/v1/projects/{project}/members/{member}", For: Operator},
	// The latest entries, or with ?after= those behind a position. Zero is the start.
	// ?agent=, ?kind= and ?limit= are those of the transcript.
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/activity", For: Operator, Response: Activity{}},
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/setup/logs", For: Operator}, // Text.
}

// Member is a Member or the Manager of a project. The Manager has an ID of its own
// too, see Project.Manager, and is used in the same routes.
type Member struct {
	ID       id.Member  `json:"id"`
	Role     MemberRole `json:"role"`
	Name     string     `json:"name"`
	Archived bool       `json:"archived"`
	Choice   Choice     `json:"choice"`        // For the next turn.
	Revision int64      `json:"revision"`      // Of the name and the choice, see EditMember.
	Busy     bool       `json:"busy"`          // A turn runs, or something waits to start one.
	Stop     *Stop      `json:"stop,omitzero"` // Left out if nothing keeps it from working.
	// What it does right now, and since when. Left out if it does nothing.
	Phase      Phase     `json:"phase,omitempty"`
	PhaseSince time.Time `json:"phase_since,omitzero"`
	// Turns that keep the member or a subagent from working until somebody acts.
	Stuck []StuckTurn `json:"stuck,omitempty"`
	// Since when it is one of the owner's topics, which the sidebar lists, the oldest
	// first. Left out if it is none. A member becomes one when the owner and the member
	// write to each other, or when the Manager says so. It stops being one when the owner
	// or the Manager takes it off, or when it is archived. The Manager never is one.
	TopicSince time.Time `json:"topic_since,omitzero"`
	// When it or a subagent last did something in a turn. Left out if it never worked.
	LastActive time.Time `json:"last_active,omitzero"`
	// How its Machine is. A member can think and answer while it is not ready.
	Machine MemberMachine `json:"machine"`
	Place   id.Place      `json:"place,omitzero"` // Left out if the Machine is gone.
	Folder  string        `json:"folder,omitzero"`
	Unread  int64         `json:"unread"` // Message.Number of the newest unread message to the owner. 0 if there is none.
}

type MemberRole string

const (
	RoleManager MemberRole = "manager"
	RoleMember  MemberRole = "member"
)

// Phase is a part of a turn. A new one is announced as a change, at most once a second.
type Phase string

const (
	PhaseStarting   Phase = "starting"
	PhaseInference  Phase = "inference" // The model thinks or writes.
	PhaseTools      Phase = "tools"
	PhaseCompacting Phase = "compacting"
	PhaseSettling   Phase = "settling"   // The model has finished. Its work is being saved.
	PhaseRecovering Phase = "recovering" // Core finds out how the last turn ended.
)

// Stop says why a member does not work. Only the reason that matters most is given.
type Stop struct {
	Reason StopReason `json:"reason"`
	Resume bool       `json:"resume"`         // Resuming, or a new message, continues it. Otherwise it continues by itself.
	Until  time.Time  `json:"until,omitzero"` // When it continues by itself, if that is known.

	// Only with StopSignIn: the provider does not accept the account, although its login
	// is valid. Signing in again does not help then. Suggest another account, or to solve
	// it with the provider.
	Account AccountRefusal `json:"account,omitempty"`
}

type AccountRefusal string

const (
	AccountOnHold     AccountRefusal = "on_hold"
	AccountUnverified AccountRefusal = "unverified"  // The person has to verify something first.
	AccountNotAllowed AccountRefusal = "not_allowed" // Its organization does not allow this use.
)

type StopReason string

const (
	StopPaused   StopReason = "paused"
	StopReady    StopReason = "ready"         // What stopped it is over, for example because the choice has changed.
	StopLimit    StopReason = "limit_reached" // Of the account.
	StopRetrying StopReason = "retrying"      // The provider failed. It tries again.
	StopChecking StopReason = "checking"      // It is not known yet how the last turn ended.
	StopSignIn   StopReason = "authentication_required"
	StopDenied   StopReason = "selection_denied" // The project does not allow the choice any more.
	StopModel    StopReason = "model_unavailable"
	StopProvider StopReason = "provider_unavailable"
	StopArchive  StopReason = "archive_unavailable" // The conversation could not be saved for another account.
	StopImages   StopReason = "images_unavailable"
	StopFailed   StopReason = "failed" // Anything else.
)

// StuckTurn is a turn of which Core could not find out how it ended. Its agent waits,
// and cannot get another account or model. Usually that is because the account of the
// turn does not work any more. Once it works again, resuming the agent can settle the turn.
//
// Otherwise a person can continue without it. Its messages are delivered again, and the
// agent hears what the turn did, so that it checks before it repeats anything. Say that
// the turn may have finished after all, and that its answer is lost then.
type StuckTurn struct {
	Turn     id.Run `json:"turn"`
	Subagent string `json:"subagent,omitempty"` // Its name, or its ID if it has none. Empty for the member itself.
}

// AbandonTurn names the turn that the person saw, so that it never means a later one.
type AbandonTurn struct {
	Turn id.Run `json:"turn"`
}

// CreateMember starts a member with its first message. Its name is the beginning of
// that message. The answer comes before its Machine is ready.
//
// "denied" means that the choice is not allowed or not offered any more, "invalid"
// also that an attachment has expired or was sent already, and "busy" that the
// project itself is still being set up.
type CreateMember struct {
	Content     string          `json:"content"`               // Up to 2 MiB.
	Attachments []id.Attachment `json:"attachments,omitempty"` // Up to 256.
	Choice      Choice          `json:"choice"`
	Place       id.Place        `json:"place,omitzero"`
	Folder      string          `json:"folder,omitzero"`
}

// EditMember changes what it has. A new account is for the subagents too. Revision is
// the one that the person saw. If it is not the current one, nothing changes, and
// Error.Current is the Member.
type EditMember struct {
	Revision int64   `json:"revision"`
	Name     string  `json:"name,omitempty"`
	Choice   *Choice `json:"choice,omitempty"`
}

// RetrySetup keeps the Machine. UseProjectSetup runs the script that the project has now
// instead of the one that failed, and is "invalid" if no script has failed.
type RetrySetup struct {
	UseProjectSetup bool `json:"use_project_setup"`
}

// Activity is what a member and its subagents do and have just done. Texts have up
// to 240 characters. The transcript has all of it.
type Activity struct {
	Current []Work   `json:"current"` // In the order it started.
	Recent  []Glance `json:"recent"`  // The oldest first.
}

// Work is a turn or a command that runs now.
type Work struct {
	Agent      id.Agent  `json:"agent"`
	Name       string    `json:"name,omitempty"` // Of the subagent.
	Since      time.Time `json:"since"`
	Phase      string    `json:"phase"` // starting, inference, tools, compacting, settling, recovering, or bash for a command
	Model      string    `json:"model,omitempty"`
	Command    string    `json:"command,omitempty"`
	Background bool      `json:"background,omitzero"`
}

// Glance is an entry of a transcript in short.
type Glance struct {
	Position int64     `json:"position"`
	At       time.Time `json:"at"`
	Agent    id.Agent  `json:"agent"`
	Kind     string    `json:"kind"`
	Outcome  string    `json:"outcome"` // Of the turn, see Entry.
	Text     string    `json:"text,omitempty"`
	Tool     string    `json:"tool,omitempty"`
	Failed   bool      `json:"failed,omitzero"`
}

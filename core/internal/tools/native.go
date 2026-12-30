package tools

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link"
)

// Native binds the provider's tool calls to the current turn. No argument
// supplied by the model can select a different caller or Machine.
type Native struct {
	DB       *store.DB
	Jobs     *commands.Service
	Bash     *bash.Service
	Loop     *loop.Service
	Mail     workflows.Mail
	Machines *machines.Service
}

func (*Native) Definitions(a team.Subject) []provider.Tool {
	// Keep these stable across turns. Session identity includes the ordered
	// schemas, so describe routes by role without enumerating live agents.
	var recipients, to string
	switch a.Role {
	case team.Manager:
		recipients = "the human or a member"
		to = "Use human or a member ID."
	case team.Subagent:
		recipients = "your parent"
		to = "Use parent."
	default:
		recipients = "the human, the manager or one of your subagents"
		to = "Use human, manager, or a subagent name or ID (ag-...)."
	}
	messageSchema := fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "to": {"type":"string","description":%q},
    "content": {"type":"string","description":"Message in Markdown."},
    "attachments": {"type":"array","items":{"type":"string"},"description":"File or directory paths on your Machine, absolute or starting with ~/."},
    "reply_to": {"type":"string","description":"Earlier message ID shared with this recipient, for example m42."}
  },
  "required": ["to","content"],
  "additionalProperties": false
}`, to)
	return []provider.Tool{
		{Name: bash.Name, Description: bash.Description, InputSchema: compactSchema(bash.InputSchema)},
		{Name: "send_message", Description: "Send a Markdown message to " + recipients + ". Returns the message ID. You can send text even when your Machine is unavailable. Local attachments require Machine access.", InputSchema: compactSchema(messageSchema)},
	}
}

// Match the compact representation saved by the SDK.
func compactSchema(raw string) json.RawMessage {
	var schema bytes.Buffer
	if err := json.Compact(&schema, []byte(raw)); err != nil {
		panic(err)
	}
	return schema.Bytes()
}

func toolError(text string) (provider.ToolResult, error) {
	return provider.ToolResult{Text: text, IsError: true}, nil
}

// Recheck after slow work, in the transaction that admits the effect.
func (n *Native) current(tx *store.Tx, at loop.Attempt) (team.Subject, error) {
	who, err := team.Resolve(tx, team.Agent(at.Agent))
	if err != nil {
		return team.Subject{}, err
	}
	if who.Archived || who.Machine != at.Machine || who.Member != at.Member || who.Project != at.Project {
		return team.Subject{}, problem.Denied
	}
	states, err := n.Loop.Status(tx, []id.Agent{at.Agent})
	if err != nil {
		return team.Subject{}, err
	}
	st := states[at.Agent]
	if st.Run != at.Run || st.Activity != loop.Working || st.Waiting == loop.Recovery {
		return team.Subject{}, problem.Denied
	}
	return who, nil
}

func scope(at loop.Attempt) bash.Scope {
	return bash.Scope{Agent: at.Agent, Machine: at.Machine, Cwd: at.Cwd, Run: at.Run}
}

func (n *Native) Call(ctx context.Context, at loop.Attempt, c provider.ToolCall, release <-chan struct{}) (provider.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return provider.ToolResult{}, err
	}
	if at.Run == "" || c.ID == "" {
		return toolError("Missing turn or tool call ID.")
	}
	switch c.Name {
	case "send_message":
		var msg struct {
			To          string   `json:"to"`
			Content     string   `json:"content"`
			ReplyTo     string   `json:"reply_to"`
			Attachments []string `json:"attachments"`
		}
		if jsonv2.Unmarshal(c.Arguments, &msg, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(msg.To) == "" || strings.TrimSpace(msg.Content) == "" {
			return toolError("Expected to and content. Optional fields are attachments and reply_to.")
		}
		if msg.To == "self" {
			return toolError("Choose a recipient. Self-messages are available from tools message send self in Bash.")
		}
		m, err := n.Mail.SendAgent(ctx, func(tx *store.Tx) (team.Subject, error) { return n.current(tx, at) },
			messages.Draft{Key: messages.Key(at.Run, c.ID), To: msg.To, Content: msg.Content, ReplyTo: msg.ReplyTo, Attachments: msg.Attachments})
		if ctx.Err() != nil {
			return provider.ToolResult{}, ctx.Err()
		}
		if err != nil {
			return toolError(messageError(err))
		}
		fault.Point("tools/message/after-send")
		return provider.ToolResult{Text: "Sent " + m.Ref()}, nil
	case bash.Name:
	default:
		return toolError("Unknown native tool.")
	}
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	select {
	case <-release:
		cancel()
	default:
		go func() {
			select {
			case <-release:
				cancel()
			case <-wait.Done():
			}
		}()
	}
	// A command may use the attachments that the model has just been told about.
	if n.Mail.Messages != nil {
		if err := n.Mail.Messages.Settled(wait, at.Agent); err != nil && wait.Err() == nil {
			return provider.ToolResult{}, err
		}
	}
	receipt, err := n.Bash.Invoke(wait, scope(at), c.ID, c.Arguments, func(tx *store.Tx) error {
		if err := wait.Err(); err != nil {
			return err
		}
		_, err := n.current(tx, at)
		return err
	})
	switch {
	case err == nil:
		return provider.ToolResult{Text: receipt.Result.Text, Images: images(receipt.Result.Images), IsError: receipt.Result.IsError}, nil
	case ctx.Err() != nil:
		return provider.ToolResult{}, ctx.Err()
	case receipt.ID != "":
		return toolError("Command outcome unknown. Check existing effects before retrying.")
	}
	const notStarted = "Command was not started. "
	switch {
	case errors.Is(err, context.Canceled):
		return toolError(notStarted + "New input arrived before dispatch.")
	case errors.Is(err, context.DeadlineExceeded):
		return toolError(notStarted + "Timed out waiting for the Machine to become ready.")
	case errors.Is(err, link.ErrInvalid):
		return toolError(notStarted + "Invalid Bash arguments. Check command, cwd, wait and timeout.")
	case errors.Is(err, link.ErrOffline), errors.Is(err, link.ErrUnavailable):
		return toolError(notStarted + "Machine unavailable. Check its connection before retrying.")
	case errors.Is(err, problem.NotFound):
		return toolError(notStarted + "The Machine or command record is missing.")
	}
	if _, ok := problem.Of(err); ok {
		return toolError(notStarted + err.Error())
	}
	return toolError(notStarted + "Core could not prepare the command.")
}

func images(in []commands.Image) (out []provider.Image) {
	for _, img := range in {
		out = append(out, provider.Image{MIMEType: img.MIMEType, Data: img.Data})
	}
	return out
}

func (n *Native) Evidence(ctx context.Context, at loop.Attempt, c provider.ToolCall) (out loop.Evidence, err error) {
	err = n.DB.Read(ctx, func(tx *store.Tx) error {
		switch c.Name {
		case "send_message":
			m, ok, err := messages.Sent(tx, at.Subject, messages.Key(at.Run, c.ID))
			if err != nil {
				return err
			}
			if ok {
				out = loop.Evidence("Message already delivered to the inbox. Do not send again. " + m.Ref())
			}
		case bash.Name:
			st, err := n.Jobs.Lookup(tx, bash.CommandKey(scope(at), c.ID))
			if errors.Is(err, problem.NotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if st.Kind != commands.AgentBash || st.Agent != at.Agent || st.Machine != at.Machine {
				return problem.Denied
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Existing Bash command [b%d]. Last recorded state %s. Core did not restart it.", st.Number, st.Command.State)
			if st.Command.LogPath != "" {
				fmt.Fprintf(&b, " Log %s", st.Command.LogPath)
			}
			if r := st.Command.Result; r != nil {
				if r.ExitCode != nil {
					fmt.Fprintf(&b, " Exit code %d.", *r.ExitCode)
				}
				if len(r.Tail) > 0 {
					fmt.Fprintf(&b, "\n%s", strings.ToValidUTF8(string(r.Tail), "�"))
				}
			}
			out = loop.Evidence(b.String())
		}
		return nil
	})
	return out, err
}

func (n *Native) Deliver(tx *store.Tx, st commands.Status, notice commands.Notice) error {
	who, err := team.Find(tx, st.Agent)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if who.Machine != st.Machine {
		return problem.Conflict
	}
	// A command can print arbitrary bytes. NUL is not valid in an input;
	// passing one through would roll back every retry of the same notice.
	text := strings.ReplaceAll(notice.Output, "\x00", "�")
	return n.Loop.Enqueue(tx, st.Agent, loop.Input{Key: notice.Key, Kind: loop.KindBash, Delivery: team.Notice, Text: text, Attachments: notice.Paths, Images: images(notice.Images), At: st.FinishedAt,
		Bash: &loop.Bash{Ref: notice.Ref, Exit: notice.Exit, Status: notice.Status, Duration: notice.Duration}})
}

package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// A provider validates an entire prompt, not the individual arrivals. Split
// first. Only an input refused by itself gets a replacement notice. Like any
// input, it remains pending until its turn commits, including across restart.
func (s *Service) refusedInput(ctx context.Context, a admission, p plan, stored bool) error {
	return s.save(ctx, func(tx *store.Tx) error {
		if _, _, revision, err := team.Assignment(tx, a.Agent); err != nil || revision != a.revision {
			return err
		}
		if stored {
			// Never interpret an uncertain turn or a tool failure as a refusal.
			var clean bool
			if err := tx.QueryRow(`SELECT state='rolled_back' AND NOT EXISTS(SELECT 1 FROM transcript WHERE run=?1 AND sequence>0) FROM turns WHERE run=?1`, p.turn.run).Scan(&clean); err != nil {
				return err
			}
			if !clean {
				return ErrConflict
			}
		}
		keys, err := json.Marshal(p.batch.keys)
		if err != nil {
			return err
		}
		mode := "single"
		if len(p.batch.keys) == 1 {
			mode = "notice"
		}
		if err := changed(int64(len(p.batch.keys)))(tx.Exec(`UPDATE inputs SET retry=? WHERE agent=? AND run IS NULL AND retry<>'notice' AND key IN (SELECT value FROM json_each(?))`, mode, a.Agent, string(keys))); err != nil {
			return err
		}
		if mode == "notice" {
			in, err := scanInput(tx.QueryRow(received+`AND i.key=?`, a.Agent, p.batch.head()))
			if err != nil {
				return err
			}
			if err := s.notifySender(tx, a.Subject, in); err != nil {
				return err
			}
		}
		return s.touch(tx, a.Project, a.Member)
	})
}

// Never put a provider's raw error, user content or attachments in a notice.
func refusalText(in Received) string {
	what := fmt.Sprintf("Input %d", in.Arrival)
	switch in.Kind {
	case KindBash:
		what = "The output of command " + in.Bash.Ref
	case KindMessage:
		what = "Message " + in.Ref + " from " + in.From
	}
	text := what + " was not delivered. The provider rejected its content as invalid."
	if in.Digest != "" {
		text += " Try sending the text without inline images."
	}
	if in.Kind == KindMessage && in.From == string(team.Human) {
		text += " Tell the human that the message was not delivered and ask them to resend it."
	}
	return text
}

func (s *Service) notifySender(tx *store.Tx, recipient team.Subject, in Received) error {
	if in.Kind != KindMessage || in.Trigger != nil || in.From == string(team.Human) || in.From == "self" {
		return nil
	}
	sender, err := team.Route(tx, recipient, in.From)
	if errors.Is(err, problem.NotFound) {
		return nil // A removed sender cannot receive a notice.
	}
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Your message %s to %s was not delivered. The provider rejected its content as invalid.", in.Ref, recipient.AddressFor(sender.Subject))
	if in.Digest != "" {
		text += " Try sending the text without inline images."
	}
	return s.Enqueue(tx, sender.Agent, Input{Key: fmt.Sprintf("input-refused:%d", in.Arrival), Kind: KindSystem, Delivery: team.Notice, Text: text})
}

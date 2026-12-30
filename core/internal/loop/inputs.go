package loop

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Kind says how the model sees an input.
type Kind string

const (
	KindMessage Kind = "message" // From a person, an agent or an automation.
	KindBash    Kind = "bash"    // A command has finished.
	KindSystem  Kind = "system"  // From Core.
)

// Input is something for an agent to react to. It never changes once stored.
type Input struct {
	Key      string        `json:"key"` // What it is made of, such as a message or a command. Unique for the agent.
	Kind     Kind          `json:"kind"`
	Delivery team.Delivery `json:"delivery"` // Direct or Notice.
	Text     string        `json:"text"`

	// Of a message.
	Ref     string   `json:"ref,omitempty"`  // How agents name it, such as m42.
	From    string   `json:"from,omitempty"` // How the recipient can address the sender.
	Name    string   `json:"name,omitempty"` // Of the sender at that time.
	Reply   *Reply   `json:"reply,omitempty"`
	Trigger *Trigger `json:"trigger,omitempty"`

	Bash *Bash `json:"bash,omitempty"`

	Attachments []string             `json:"attachments,omitempty"` // Paths on the Machine of the agent, also of the images.
	Images      []Image              `json:"-"`
	Digest      provider.ImageDigest `json:"digest,omitempty"` // Set by Enqueue.
	At          time.Time            `json:"-"`                // Zero means now.
}

// Image is an image that the model sees. Modules that may not use provider name it so.
type Image = provider.Image

// Reply quotes the message that a message answers.
type Reply struct {
	Ref     string `json:"ref"`
	From    string `json:"from"`
	Excerpt string `json:"excerpt"`
}

// Trigger is what made an automation send a message.
type Trigger struct {
	Type string          `json:"type"`
	Run  string          `json:"run"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Bash describes a command that has finished.
type Bash struct {
	Ref      string `json:"ref"` // Such as b7.
	Exit     string `json:"exit,omitempty"`
	Status   string `json:"status,omitempty"`
	Duration string `json:"duration,omitempty"`
}

// What a provider accepts in one message.
const (
	maxImages     = 16
	maxImageBytes = 10 << 20
	maxBatch      = 1000
)

func (in Input) validate() error {
	switch {
	case in.Key == "" || !validText(in.Key) || !validText(in.Text):
		return problem.Invalid.Errorf("an input needs a key and valid text")
	case in.Kind != KindMessage && in.Kind != KindBash && in.Kind != KindSystem,
		in.Kind == KindMessage && in.From == "", (in.Kind == KindBash) != (in.Bash != nil):
		return problem.Invalid.Errorf("an input does not match its kind")
	case in.Kind != KindBash && strings.TrimSpace(in.Text) == "":
		return problem.Invalid.Errorf("an input needs text")
	case in.Delivery != team.Direct && in.Delivery != team.Notice:
		return problem.Invalid.Errorf("an input is direct or a notice")
	}
	size := 0
	for _, im := range in.Images {
		size += len(im.Data)
	}
	if len(in.Images) > maxImages || size > maxImageBytes {
		// It could never be delivered, and would hold up everything behind it.
		return problem.TooLarge.Errorf("an input can have up to 16 images with 10 MiB together")
	}
	return nil
}

func validText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// Enqueue stores an input for an agent. The same input again changes nothing, and
// a different one under the same key is refused.
//
// A direct input continues a paused or stopped agent. It does not cut short the
// delay after a failure, and is not sent into a limit. A notice only waits.
func (s *Service) Enqueue(tx *store.Tx, to id.Agent, in Input) error {
	if err := in.validate(); err != nil {
		return err
	}
	in.Digest = provider.DigestImages(in.Images)
	if in.At.IsZero() {
		in.At = time.Now()
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var images any
	if len(in.Images) > 0 {
		if images, err = json.Marshal(in.Images); err != nil {
			return err
		}
	}
	who, err := team.Find(tx, to)
	if err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT INTO inputs(agent, key, body, images, at) VALUES(?, ?, ?, ?, ?) ON CONFLICT(agent, key) DO NOTHING`, to, in.Key, string(body), images, in.At.UnixMilli())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var old string
		if err := tx.QueryRow(`SELECT body FROM inputs WHERE agent=? AND key=?`, to, in.Key).Scan(&old); err != nil {
			return err
		}
		if old != string(body) {
			return problem.Conflict.Errorf("the input %s already exists with other contents", in.Key)
		}
		return nil
	}
	if in.Delivery == team.Direct {
		if err := release(tx, to, false); err != nil {
			return err
		}
	}
	return s.touch(tx, who.Project, who.Member)
}

// State is where an input is.
type State string

const (
	Waiting   State = "waiting"
	Sending   State = "sending"   // Bound to a running turn.
	Recorded  State = "recorded"  // Steered, and the model has it.
	Rejected  State = "rejected"  // Steered and refused. Waits again after the turn.
	Uncertain State = "uncertain" // Its turn is being recovered.
	Delivered State = "delivered"
)

// Received is an input with its place in the queue.
type Received struct {
	Input
	retry    string
	Arrival  int64
	State    State
	Run      id.Run
	Head     string
	Attempt  string // Of the steer.
	Position int64  // Of its message in the transcript, or zero.
}

const received = `SELECT i.retry, i.arrival, i.body, i.at, coalesce(i.run, ''), coalesce(i.head, ''), coalesce(i.attempt, ''), coalesce(e.position, 0),
 CASE WHEN i.run IS NULL THEN 'waiting' WHEN i.rejected THEN 'rejected' WHEN t.state='uncertain' THEN 'uncertain'
 WHEN t.state IN ('committed', 'adopted') THEN 'delivered' WHEN i.attempt IS NOT NULL AND e.position IS NOT NULL THEN 'recorded' ELSE 'sending' END
 FROM inputs i LEFT JOIN turns t ON t.run=i.run LEFT JOIN transcript e ON e.run=i.run AND e.head=i.head WHERE i.agent=? `

func scanInput(row interface{ Scan(...any) error }) (Received, error) {
	var r Received
	var body string
	var at int64
	if err := row.Scan(&r.retry, &r.Arrival, &body, &at, &r.Run, &r.Head, &r.Attempt, &r.Position, &r.State); err != nil {
		return r, err
	}
	err := json.Unmarshal([]byte(body), &r.Input)
	r.At = time.UnixMilli(at).UTC()
	return r, err
}

// Inputs returns up to limit inputs after an arrival number, in order of arrival.
func (s *Service) Inputs(tx *store.Tx, a id.Agent, after int64, limit int) ([]Received, error) {
	return queryInputs(tx, `AND i.arrival>? ORDER BY i.arrival LIMIT ?`, a, after, limit)
}

func queryInputs(tx *store.Tx, where string, args ...any) ([]Received, error) {
	rows, err := tx.Query(received+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Received
	for rows.Next() {
		r, err := scanInput(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

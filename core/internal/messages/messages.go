package messages

import (
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

//go:embed schema
var schema embed.FS

var Schema = store.Schema{Module: "messages", Files: schema}

type Service struct {
	log   *events.Log
	loop  *loop.Service
	files *files // Nil without Open, as are the others.

	machines *machines.Service
	pending  chan struct{} // There may be something to deliver.
	settled  signal        // A delivery has ended.
}

// New returns a service that cannot keep attachments. See Open.
func New(log *events.Log, l *loop.Service) *Service { return &Service{log: log, loop: l} }

// Message is one entry of a conversation. From and To are addresses, see
// team.Subject.
type Message struct {
	Number   int64 // Counts per project.
	ID       id.Message
	Project  id.Project
	Member   id.Member
	From, To string
	Delivery team.Delivery
	Content  string
	ReplyTo  int64
	Excerpt  string
	At       time.Time

	Attachments []Attachment
}

// Ref is how agents name the message.
func (m Message) Ref() string { return ref(m.Number) }

func ref(number int64) string {
	if number == 0 {
		return ""
	}
	return "m" + strconv.FormatInt(number, 10)
}

// Number reads a reference such as m42.
func Number(ref string) (int64, bool) {
	digits, ok := strings.CutPrefix(ref, "m")
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, ok && err == nil && n > 0 && strconv.FormatInt(n, 10) == digits
}

// Draft is a message to send.
type Draft struct {
	From    team.Subject
	To      string // "human", "manager", "parent", "self", a member, or the name or ID of a subagent.
	Content string
	ReplyTo string // The reference of a message between the same two.
	// Key makes a retry safe: the same key with the same request returns the first
	// message. Clients choose their own. For a tool call, use Key.
	Key string
	// Attachments are as the request names them, so that a retry can be recognized
	// without their contents. Files has the same ones, prepared by Uploads or
	// Capture.
	Attachments []string
	Files       Files
	// Also names what else the request does. A retry must do the same.
	Also string
}

// Key is the request key of a message that a tool call sends.
func Key(run id.Run, call string) string { return "call:" + string(run) + ":" + call }

const (
	maxContent = 2 << 20
	maxExcerpt = 160
)

// digest identifies the request, for retries. The recipient is not part of it,
// because it can go by a name or an ID, and a name can pass to another agent.
func (d Draft) digest() ([]byte, error) {
	request, err := json.Marshal([]any{d.Content, d.ReplyTo, d.Attachments, d.Also})
	sum := sha256.Sum256(request)
	return sum[:], err
}

// Validate checks the request key and text of a draft before replay or routing.
func (d Draft) Validate() error {
	switch {
	case d.Key == "" || len(d.Key) > 512 || !valid(d.Key):
		return problem.Invalid.Errorf("a message needs a request key")
	case strings.TrimSpace(d.Content) == "" || !valid(d.Content):
		return problem.Invalid.Errorf("a message needs text")
	case len(d.Content) > maxContent:
		return problem.TooLarge.Errorf("a message can have up to 2 MiB of text")
	}
	return nil
}

// Replay returns the message that an earlier request with this key stored. A
// different request under the same key is a conflict, and so is one that would reach
// somebody else now. Files are not needed.
func Replay(tx *store.Tx, d Draft) (Message, bool, error) {
	m, have, err := sent(tx, d.From, d.Key)
	if err != nil || have == nil {
		return Message{}, false, err
	}
	want, err := d.digest()
	if err != nil {
		return Message{}, false, err
	}
	to, err := team.Route(tx, d.From, d.To)
	if err != nil {
		return Message{}, false, err
	}
	if string(have) != string(want) || m.To != to.Address() || m.Delivery != to.Delivery {
		return Message{}, false, problem.Conflict.Errorf("this request key was already used for a different message")
	}
	return m, true, nil
}

// Append stores a message and queues it for its recipient. Everything it changes
// is part of tx, so a message without its input cannot exist.
func (s *Service) Append(tx *store.Tx, d Draft) (Message, error) {
	if err := d.Validate(); err != nil {
		return Message{}, err
	}
	// Before anything else, because replies and archives may have changed since, and
	// its uploads are used up.
	if m, ok, err := Replay(tx, d); ok || err != nil {
		return m, err
	}
	to, err := team.Route(tx, d.From, d.To)
	if err != nil {
		return Message{}, err
	}
	return s.AppendTo(tx, d, to)
}

// AppendTo stores a message whose draft has already been validated, checked for
// replay, and routed in tx.
func (s *Service) AppendTo(tx *store.Tx, d Draft, to team.Recipient) (Message, error) {
	if d.Files.err != nil {
		return Message{}, d.Files.err
	}
	if (len(d.Attachments) == 0) != (len(d.Files.list) == 0) {
		return Message{}, errors.New("the attachments of a message were not prepared")
	}
	if d.From.Archived || to.Archived {
		return Message{}, problem.Conflict.Errorf("%s is archived", d.To)
	}
	digest, err := d.digest()
	if err != nil {
		return Message{}, err
	}
	m := Message{ID: id.New[id.Message](), Project: d.From.Project, Member: home(d.From, to), From: d.From.Address(), To: to.Address(),
		Delivery: to.Delivery, Content: d.Content, At: time.Now().UTC().Truncate(time.Millisecond)}
	var quoted Message
	if d.ReplyTo != "" {
		if quoted, err = between(tx, m, d.ReplyTo); err != nil {
			return Message{}, err
		}
		m.ReplyTo, m.Excerpt = quoted.Number, excerpt(quoted.Content, maxExcerpt)
	}
	if err := insert(tx, &m, d.Key, digest); err != nil {
		return Message{}, err
	}
	if err := s.claim(tx, &m, to, d.Files.list); err != nil {
		return Message{}, err
	}
	touched := false
	if to.Delivery != team.ToHuman {
		in := input(m, d.From, to.Subject, quoted)
		in.Attachments, in.Images = m.Paths(), d.Files.images
		if err := s.loop.Enqueue(tx, to.Agent, in); err != nil {
			return Message{}, err
		}
		touched = m.Member == to.Member
	}
	return m, s.record(tx, m, d.From, to.Subject, !touched)
}

// insert gives a message the next number of its project.
func insert(tx *store.Tx, m *Message, key string, digest []byte) error {
	err := tx.QueryRow(`INSERT INTO message_numbers(project, number) VALUES(?, 1) ON CONFLICT(project) DO UPDATE SET number=number+1 RETURNING number`, m.Project).Scan(&m.Number)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO messages(project, number, id, member, sender, recipient, delivery, content, reply_to, excerpt, at, key, digest)
 VALUES(?, ?, ?, ?, ?, ?, ?, ?, nullif(?, 0), ?, ?, ?, ?)`,
		m.Project, m.Number, m.ID, m.Member, m.From, m.To, m.Delivery, m.Content, m.ReplyTo, m.Excerpt, m.At.UnixMilli(), key, digest)
	return err
}

func input(m Message, from, to team.Subject, quoted Message) loop.Input {
	in := loop.Input{Key: string(m.ID), Kind: loop.KindMessage, Delivery: m.Delivery, Ref: m.Ref(), From: from.AddressFor(to), Text: m.Content, At: m.At}
	// The recipient knows an ID. The name says who that was when it was sent.
	if from.Role == team.Member && in.From != "self" && in.From != "parent" || from.Role == team.Subagent {
		in.Name = from.Name
	}
	if quoted.Number != 0 {
		in.Reply = &loop.Reply{Ref: quoted.Ref(), From: quoted.From, Excerpt: m.Excerpt}
		if quoted.From == m.From {
			in.Reply.From = in.From
		}
	}
	return in
}

// home is the member whose conversation shows the message.
func home(from team.Subject, to team.Recipient) id.Member {
	if to.Role == team.Human || to.Role == team.Manager && from.Role == team.Member {
		return from.Member
	}
	return to.Member
}

func (s *Service) record(tx *store.Tx, m Message, from, to team.Subject, touch bool) error {
	if from.Role == team.Subagent || to.Role == team.Subagent {
		return nil // Between a member and its subagents.
	}
	data, err := json.Marshal(map[string]string{"id": m.Ref(), "from": m.From, "to": m.To})
	if err != nil {
		return err
	}
	err = s.log.Record(tx, events.Event{Project: m.Project, Member: m.Member, Type: events.MessageSent, Sender: from.Agent, Data: data})
	if !touch {
		return err
	}
	return errors.Join(err, s.log.TouchMember(tx, m.Project, m.Member))
}

func valid(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// excerpt returns up to limit characters of a text on one line.
func excerpt(content string, limit int) string {
	runes := []rune(strings.Join(strings.Fields(content), " "))
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return string(runes)
}

const columns = `SELECT number, id, project, member, sender, recipient, delivery, content, coalesce(reply_to, 0), excerpt, at, digest FROM messages `

func scan(row interface{ Scan(...any) error }) (m Message, digest []byte, err error) {
	var at int64
	err = row.Scan(&m.Number, &m.ID, &m.Project, &m.Member, &m.From, &m.To, &m.Delivery, &m.Content, &m.ReplyTo, &m.Excerpt, &at, &digest)
	m.At = time.UnixMilli(at).UTC()
	return m, digest, err
}

func sent(tx *store.Tx, from team.Subject, key string) (Message, []byte, error) {
	m, digest, err := scan(tx.QueryRow(columns+`WHERE project=? AND sender=? AND key=?`, from.Project, from.Address(), key))
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, nil, nil
	}
	list := []Message{m}
	err = errors.Join(err, attachments(tx, list))
	return list[0], digest, err
}

// Sent looks for the message that an earlier request with this key stored. After
// a crash it tells whether the message went out.
func Sent(tx *store.Tx, from team.Subject, key string) (Message, bool, error) {
	m, digest, err := sent(tx, from, key)
	return m, digest != nil, err
}

// between finds a message that the two participants of m exchanged before.
func between(tx *store.Tx, m Message, reply string) (Message, error) {
	none := problem.NotFound.Errorf("there is no message %s in this conversation", reply)
	number, ok := Number(reply)
	if !ok {
		return Message{}, none
	}
	old, _, err := scan(tx.QueryRow(columns+`WHERE number=? AND project=? AND (sender=? AND recipient=? OR sender=? AND recipient=?)`,
		number, m.Project, m.From, m.To, m.To, m.From))
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, none
	}
	return old, err
}

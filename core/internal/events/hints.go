package events

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

// hintPause is the least time between two hints about the same object.
const hintPause = time.Second

// hints tells open streams about what is only in memory, such as the phase of a turn.
// Nothing is stored, so a client that is away misses a hint. It reads everything again
// when it returns.
type hints struct {
	mu        sync.Mutex
	listeners map[*Hints]struct{}
	// The objects of the last pause, and whether there is a newer hint about them.
	recent map[Change]bool
}

// Hints collects the hints for one stream. Close ends it.
type Hints struct {
	// New has a value when there is something to take.
	New  chan struct{}
	all  *hints
	open map[Change]struct{}
}

func (l *Log) Hints() *Hints {
	h := &Hints{New: make(chan struct{}, 1), all: &l.hints, open: map[Change]struct{}{}}
	l.hints.mu.Lock()
	defer l.hints.mu.Unlock()
	l.hints.listeners[h] = struct{}{}
	return h
}

func (h *Hints) Close() {
	h.all.mu.Lock()
	defer h.all.mu.Unlock()
	delete(h.all.listeners, h)
}

// Take returns the objects with a hint since the last call, without a number.
func (h *Hints) Take() []Change {
	h.all.mu.Lock()
	defer h.all.mu.Unlock()
	out := slices.Collect(maps.Keys(h.open))
	clear(h.open)
	return out
}

// Hint says that an object shows something else now, although nothing was stored. Call
// it after the change. Several hints within a second become one at its end.
func (l *Log) Hint(kind Kind, id string) {
	l.hint(Change{Kind: kind, ID: id})
}

// HintMember announces an unstored change to a member, naming its project.
func (l *Log) HintMember(project id.Project, member id.Member) {
	if member == "" {
		return
	}
	l.hint(Change{Kind: Member, ID: string(member), Project: project})
}

func (l *Log) hint(c Change) {
	h := &l.hints
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, soon := h.recent[c]; soon {
		h.recent[c] = true
	} else if len(h.listeners) > 0 {
		h.send(c)
	}
}

func (h *hints) send(c Change) {
	for l := range h.listeners {
		l.open[c] = struct{}{}
		select {
		case l.New <- struct{}{}:
		default:
		}
	}
	h.recent[c] = false
	time.AfterFunc(hintPause, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.recent[c] {
			h.send(c)
		} else {
			delete(h.recent, c)
		}
	})
}

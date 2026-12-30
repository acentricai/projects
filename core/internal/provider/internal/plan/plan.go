// Package plan owns the immutable wire payload. Only adapters can
// construct a plan or check its binding to a target request.
package plan

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

type Format string

const (
	Native Format = "native_messages"
	Text   Format = "attributed_text"
)

// Report counts omitted pairs and interim messages across all supplied turns,
// including turns dropped for budget reasons. Digest binds the payload and target.
type Report struct {
	ReusedTurns                      int // Verified prior turns left in the native session.
	Format                           Format
	IncludedTurns, OmittedTurns      int
	OmittedToolPairs, OmittedInterim int
	EncodedBytes                     int
	Digest                           string
}

// Anchor records full application log coverage, including the policy used
// for imported events. It never contains conversation text.
type Anchor struct {
	Configuration  string
	Turns          int
	Digest         string
	Imported       bool
	IncludeTools   bool
	IncludeInterim bool
}

type Handoff struct {
	prior, through Anchor
	payload        string
	report         Report
	binding        [32]byte
}

func New(binding [32]byte, payload string, report Report, prior, through Anchor) *Handoff {
	report.EncodedBytes = len(payload)
	h := sha256.New()
	h.Write(binding[:])
	_ = json.NewEncoder(h).Encode([2]Anchor{prior, through})
	h.Write([]byte(payload))
	report.Digest = fmt.Sprintf("%x", h.Sum(nil))
	return &Handoff{prior: prior, through: through, payload: payload, report: report, binding: binding}
}

func (h *Handoff) Preview() string              { return h.payload }
func (h *Handoff) Report() Report               { return h.report }
func Matches(h *Handoff, binding [32]byte) bool { return h.report.Digest != "" && h.binding == binding }

func Prior(h *Handoff) Anchor   { return h.prior }
func Through(h *Handoff) Anchor { return h.through }

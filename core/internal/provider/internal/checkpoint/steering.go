package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/acentricai/projects/core/internal/provider"
)

// SteerIntent is written before dispatch. The native client ID is independent
// of the caller's key. Only a digest of the input is retained here.
type SteerIntent struct {
	Receipt     provider.SteerReceipt
	ClientID    string
	Digest      string
	Layout      provider.InputLayout `json:",omitempty"`
	ImageDigest provider.ImageDigest `json:",omitempty"`
}

func TextDigest(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

func (r Record) validSteers() bool {
	check := func(entries []provider.SteerReceipt, pending bool) bool {
		keys := map[string]bool{}
		for i, e := range entries {
			if e.AttemptID == "" || e.AttemptID != entries[0].AttemptID || strings.TrimSpace(e.MessageID) == "" || keys[e.MessageID] {
				return false
			}
			keys[e.MessageID] = true
			switch e.State {
			case provider.SteerRecorded, provider.SteerRejected:
			case provider.SteerPending, provider.SteerAccepted, provider.SteerUncertain:
				if !pending || i != len(entries)-1 {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if r.LastCommitted != nil && !check(r.LastCommitted.Steers, false) {
		return false
	}
	var receipts []provider.SteerReceipt
	seen := map[string]bool{}
	for _, s := range r.SteerLog {
		d, err := hex.DecodeString(s.Digest)
		if !s.ImageDigest.Valid() || r.Interrupted == nil || r.PromptID == "" || s.ClientID == "" || seen[s.ClientID] || s.ClientID == r.PromptID || err != nil || len(d) != sha256.Size {
			return false
		}
		seen[s.ClientID] = true
		receipts = append(receipts, s.Receipt)
	}
	return check(receipts, true)
}

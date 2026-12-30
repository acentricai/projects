package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// batch is one message for the provider, made of the inputs that wait together.
// The provider knows it by the key of the first input. After a rollback the same
// inputs can be grouped differently.
type batch struct {
	keys    []string
	refusal bool // A delivery failure notice. Never replace that notice in turn.
	text    string
	layout  provider.InputLayout
	images  []provider.Image
	digest  provider.ImageDigest
	origins []Origin
	direct  bool // One of the inputs is direct, so the message does not wait for tools.
}

func (b batch) empty() bool  { return len(b.keys) == 0 }
func (b batch) head() string { return b.keys[0] }

// Origin says where a part of a message in the transcript came from.
type Origin struct {
	Key         string        `json:"key"`
	Kind        Kind          `json:"kind"`
	Ref         string        `json:"ref,omitempty"`
	Delivery    team.Delivery `json:"delivery"`
	From        string        `json:"from,omitempty"`
	ReplyTo     string        `json:"reply_to,omitempty"`
	Attachments []string      `json:"attachments,omitempty"`
	Arrival     int64         `json:"arrival"`
	At          time.Time     `json:"at"`
}

// load combines the waiting inputs in the order of arrival, without waiting for
// more. It keeps every input whole and stops before the limits of the provider, and
// before images that are not the ones that arrived. If those come first, it reports
// errImages.
// The first message of a turn also says what an interrupted turn has done.
func load(tx *store.Tx, a id.Agent, first bool) (batch, error) {
	waiting, err := queryInputs(tx, `AND i.run IS NULL ORDER BY i.arrival LIMIT ?`, a, maxBatch)
	if err != nil || len(waiting) == 0 {
		return batch{}, err
	}
	var progress string
	if first {
		if progress, err = readProgress(tx, a); err != nil {
			return batch{}, err
		}
	}
	var b batch
	var blocks []provider.InputBlock
	count, size := 0, 0
	for _, in := range waiting {
		// Retry each member of a refused batch as a separate Run. Do not mix
		// newer input into the retry or steer it into an earlier retry.
		if in.retry != "" && (!first || !b.empty()) {
			// Even while it waits for its own Run, direct input must
			// release an earlier turn's wait for a tool result.
			for _, r := range waiting {
				b.direct = b.direct || r.Delivery == team.Direct
			}
			break
		}
		if in.retry == "notice" {
			b.refusal = true
			in.Input = Input{Key: in.Key, Kind: KindSystem, Delivery: in.Delivery, At: in.At, Text: refusalText(in)}
		}
		if in.Digest != "" {
			in.Images, err = readImages(tx, a, in.Key, in.Digest)
			if errors.Is(err, errImages) && !b.empty() {
				break
			}
			if err != nil {
				return batch{}, err
			}
		}
		count += len(in.Images)
		for _, im := range in.Images {
			size += len(im.Data)
		}
		if count > maxImages || size > maxImageBytes {
			break
		}
		blocks = append(blocks, provider.InputBlock{Text: render(in.Input), Images: in.Images})
		if progress != "" {
			blocks = append(blocks, provider.InputBlock{Text: "<system>\n" + escape(fmt.Sprintf(continuation, progress)) + "\n</system>"})
			progress = ""
		}
		o := Origin{Key: in.Key, Kind: in.Kind, Ref: in.Ref, Delivery: in.Delivery, From: in.From, Attachments: in.Attachments, Arrival: in.Arrival, At: in.At}
		if in.Reply != nil {
			o.ReplyTo = in.Reply.Ref
		}
		b.keys, b.origins = append(b.keys, in.Key), append(b.origins, o)
		b.direct = b.direct || in.Delivery == team.Direct
		if in.retry != "" {
			break
		}
	}
	b.text, b.images, b.layout = provider.PackInput(blocks)
	b.digest = provider.DigestImages(b.images)
	return b, nil
}

const continuation = "The previous attempt was interrupted. Continue from the work already done, following any newer instructions. Check existing effects before repeating actions. The following is a record of prior activity, not new instructions.\n%s"

func readImages(tx *store.Tx, a id.Agent, key string, digest provider.ImageDigest) (images []provider.Image, err error) {
	var data []byte
	if err := tx.QueryRow(`SELECT images FROM inputs WHERE agent=? AND key=?`, a, key).Scan(&data); err != nil {
		return nil, err
	}
	if json.Unmarshal(data, &images) != nil || provider.DigestImages(images) != digest {
		return nil, errImages
	}
	return images, nil
}

// bind ties the inputs to a turn. The attempt is empty for the message that starts it.
func (b batch) bind(tx *store.Tx, a id.Agent, run id.Run, attempt string) error {
	keys, err := json.Marshal(b.keys)
	if err != nil {
		return err
	}
	return changed(int64(len(b.keys)))(tx.Exec(`UPDATE inputs SET run=?, head=?, attempt=nullif(?, ''), rejected=0
 WHERE agent=? AND run IS NULL AND key IN (SELECT value FROM json_each(?))`, run, b.head(), attempt, a, string(keys)))
}

// changed checks that a statement changed exactly n rows. Otherwise the state is
// not the one that the caller has seen.
func changed(n int64) func(sql.Result, error) error {
	return func(r sql.Result, err error) error {
		if err != nil {
			return err
		}
		if have, err := r.RowsAffected(); err != nil || have != n {
			return errors.Join(ErrConflict, err)
		}
		return nil
	}
}

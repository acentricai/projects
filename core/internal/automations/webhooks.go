package automations

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"net/http"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/store"
)

// Deliver authenticates the unmodified request without occupying the writer.
// A concurrent rotation, removal or change of source invalidates that proof.
func (s *Service) Deliver(ctx context.Context, path string, headers http.Header, body []byte) error {
	if len(body) > MaxWebhookBody {
		return ErrInvalid
	}
	var c candidate
	var mode string
	var credential []byte
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT d.project,d.id,json_extract(CAST(x.spec AS TEXT),'$.webhook'),x.credential
 FROM triggers x JOIN automations d ON d.id=x.automation WHERE x.path=?`, path).Scan(&c.project, &c.key, &mode, &credential)
	})
	if err != nil {
		return missing(err)
	}
	in, err := authenticate(mode, credential, headers, body)
	if err != nil {
		return err
	}
	if mode == "github" && in.Event == "ping" {
		return nil
	}
	data, err := json.Marshal(in)
	if err != nil {
		return ErrInvalid
	}
	fault.Point("automations/webhook/authenticated")
	return s.db.Write(ctx, func(tx *store.Tx) error {
		var current []byte
		if err := tx.QueryRow(`SELECT credential FROM triggers WHERE path=? AND automation=?`, path, c.key).Scan(&current); err != nil {
			return missing(err)
		}
		if !hmac.Equal(current, credential) {
			return ErrMissing
		}
		d, err := s.source(tx, c)
		if err != nil {
			return err
		}
		key := ""
		if in.DeliveryID != "" {
			key = path + ":" + in.DeliveryID
		}
		a := Access{s: s, tx: tx, project: c.project}
		_, err = a.submit(d, "webhook", "webhook", key, data)
		return err
	})
}

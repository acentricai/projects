package automations

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/fault/faulttest"
)

func TestAutomationWebhookAdmission(t *testing.T) {
	o := fixture(t)
	d := o.create(Create{Name: "Deploy", Action: Action{Wake: "deploy"}, When: When{Webhook: "github"}})
	deliver := func(event, id string) error {
		body := []byte(` {"n":1} `)
		mac := hmac.New(sha256.New, []byte(d.GeneratedSecret))
		mac.Write(body)
		h := http.Header{}
		h.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		h.Set("X-GitHub-Event", event)
		h.Set("X-GitHub-Delivery", id)
		return o.Deliver(t.Context(), d.WebhookPath, h, body)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if err := deliver("push", "one"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(o.history(d)) != 1 {
		t.Fatal("duplicate delivery")
	}
	o.owner(func(a Access) error { _, err := a.Update(d.ID, Patch{Enabled: new(false)}); return err })
	must(t, deliver("ping", "ping"))
	must(t, deliver("push", "one"))
	if !errors.Is(deliver("release", "one"), ErrConflict) || !errors.Is(deliver("push", "two"), ErrSuspended) {
		t.Fatal("bad retry during suspension")
	}
	var rotated Definition
	o.owner(func(a Access) (err error) {
		rotated, err = a.Update(d.ID, Patch{RotateSecret: true, Enabled: new(true)})
		return err
	})
	if !errors.Is(deliver("push", "one"), ErrMissing) {
		t.Fatal("old credential accepted")
	}
	d = rotated
	must(t, deliver("push", "one"))
	if len(o.history(d)) != 1 {
		t.Fatal("rotation erased delivery ID")
	}
}

func TestRotateDuringDelivery(t *testing.T) {
	o := fixture(t)
	d := o.create(Create{Name: "Deploy", Action: Action{Wake: "deploy"}, When: When{Webhook: "bearer"}})
	h := http.Header{}
	h.Set("Authorization", "Bearer "+d.GeneratedSecret)
	at, release := faulttest.Block(t, "automations/webhook/authenticated")
	done := make(chan error, 1)
	go func() { done <- o.Deliver(t.Context(), d.WebhookPath, h, []byte(`{}`)) }()
	select {
	case <-at:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not authenticate")
	}
	var rotated Definition
	o.owner(func(a Access) (err error) { rotated, err = a.Update(d.ID, Patch{RotateSecret: true}); return err })
	release()
	if !errors.Is(<-done, ErrMissing) {
		t.Fatal("stale authentication")
	}
	h.Set("Authorization", "Bearer "+rotated.GeneratedSecret)
	for range 2 {
		must(t, o.Deliver(t.Context(), d.WebhookPath, h, []byte(`{}`)))
	}
	if len(o.history(d)) != 2 {
		t.Fatal("unkeyed delivery deduplicated")
	}
}

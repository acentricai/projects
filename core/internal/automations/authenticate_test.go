package automations

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"testing"
)

// Public interoperability vector from GitHub's webhook validation guide.
// https://docs.github.com/en/webhooks/using-webhooks/validating-webhook-deliveries
func TestAutomationWebhookSignature(t *testing.T) {
	const signature = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	key := []byte("It's a Secret to Everybody")
	data := []byte("Hello, World!")
	if !signed(key, data, signature) || signed(key, append(data, ' '), signature) || signed(key, data, "sha1="+signature[7:]) {
		t.Fatal("invalid signature check")
	}
}

func TestWebhookHeaders(t *testing.T) {
	key := []byte(rand.Text())
	body := []byte(" { } ")
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	h := http.Header{}
	h.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	h.Set("X-GitHub-Event", "push")
	h.Set("X-GitHub-Delivery", strings.Repeat("x", 256))
	_, err := authenticate("github", key, h, body)
	must(t, err)
	if _, err := authenticate("github", key, h, []byte("{}")); !errors.Is(err, ErrMissing) {
		t.Fatal("signature must cover original bytes")
	}
	for _, bad := range [][]string{nil, {""}, {"two values"}, {"a,b"}, {"x", "y"}, {"é"}, {strings.Repeat("x", 257)}} {
		h[http.CanonicalHeaderKey("X-GitHub-Delivery")] = bad
		if _, err := authenticate("github", key, h, body); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted invalid delivery metadata")
		}
	}
	digest := sha256.Sum256(key)
	h.Set("Authorization", "Bearer "+string(key))
	_, err = authenticate("bearer", digest[:], h, body)
	must(t, err)
	h.Add("Authorization", h.Get("Authorization"))
	if _, err = authenticate("bearer", digest[:], h, body); !errors.Is(err, ErrMissing) {
		t.Fatal("accepted repeated authorization")
	}
}

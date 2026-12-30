package automations

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"
)

const MaxWebhookBody = 256 << 10
const WebhookPrefix = "/webhooks/"

func printable(s string, limit int) bool {
	if len(s) == 0 || len(s) > limit {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

type webhookData struct {
	Source     string          `json:"source"`
	Event      string          `json:"event,omitempty"`
	DeliveryID string          `json:"delivery_id,omitempty"`
	Body       json.RawMessage `json:"body"`
}

func signed(key, body []byte, signature string) bool {
	digest, ok := strings.CutPrefix(signature, "sha256=")
	if !ok || len(digest) != 2*sha256.Size {
		return false
	}
	expected, err := hex.DecodeString(digest)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), expected)
}

// Accept exactly one authentication header for the configured scheme.
// Only the event name and delivery ID can accompany the JSON payload.
func authenticate(mode string, credential []byte, h http.Header, raw []byte) (webhookData, error) {
	var event, id string
	switch mode {
	case "github":
		if len(h.Values("X-Hub-Signature-256")) != 1 || !signed(credential, raw, h.Get("X-Hub-Signature-256")) {
			return webhookData{}, ErrMissing
		}
		event, id = "X-GitHub-Event", "X-GitHub-Delivery"
	case "hmac":
		if len(h.Values("X-Webhook-Signature")) != 1 || !signed(credential, raw, h.Get("X-Webhook-Signature")) {
			return webhookData{}, ErrMissing
		}
		event, id = "X-Webhook-Event", "Idempotency-Key"
	case "bearer":
		scheme, token, ok := strings.Cut(h.Get("Authorization"), " ")
		sum := sha256.Sum256([]byte(token))
		if !ok || len(h.Values("Authorization")) != 1 || !strings.EqualFold(scheme, "Bearer") || !hmac.Equal(credential, sum[:]) {
			return webhookData{}, ErrMissing
		}
		event, id = "X-Webhook-Event", "Idempotency-Key"
	default:
		return webhookData{}, ErrMissing
	}
	for _, name := range []string{event, id} {
		values := h.Values(name)
		if len(values) == 0 && mode != "github" {
			continue
		}
		if len(values) != 1 || !printable(values[0], 256) || strings.Contains(values[0], ",") {
			return webhookData{}, ErrInvalid
		}
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return webhookData{}, ErrInvalid
	}
	return webhookData{Source: mode, Event: h.Get(event), DeliveryID: h.Get(id), Body: raw}, nil
}

package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/media"
	"github.com/acentricai/projects/core/internal/provider/internal/steering"
)

var _ provider.Steering = (*Provider)(nil)

func (p *Provider) Steer(ctx context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	return p.runtime.Steer(ctx, r)
}

func (p *Provider) enableSteering(ctx context.Context, id string, s *session, b *binding) (*steering.Attempt, func()) {
	ref := provider.RunRef{SessionID: id, RunID: b.Interrupted.RunID, AttemptID: checkpoint.UUID()}
	key := digest([]byte(id))
	attempt := steering.New(ctx, ref, func(log []checkpoint.SteerIntent) error {
		next := *b
		next.SteerLog = log
		if err := p.profile.record(key, next); err != nil {
			return err
		}
		b.SteerLog = log
		return nil
	}, func(ctx context.Context, clientID, text string, images []provider.Image, layout provider.InputLayout) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var reply struct{ TurnID string }
		err := s.srv.call(ctx, "turn/steer", obj{
			"threadId": s.id, "expectedTurnId": s.turnID, "clientUserMessageId": clientID,
			"input": userInput(text, images, layout),
		}, &reply)
		if err != nil {
			return err
		}
		if reply.TurnID != s.turnID {
			return ErrProtocol
		}
		return nil
	})
	return attempt, p.runtime.EnableSteering(ref, attempt)
}

func imageURL(im provider.Image) string {
	return "data:" + im.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(im.Data)
}

// Run and Steer validate layouts before dispatch.
func userInput(text string, images []provider.Image, layout provider.InputLayout) []obj {
	parts, _ := layout.Split(text, images)
	var input []obj
	for _, part := range parts {
		input = append(input, obj{"type": "text", "text": part.Text, "text_elements": []any{}})
		for _, im := range part.Images {
			input = append(input, obj{"type": "image", "url": imageURL(im)})
		}
	}
	return input
}

// Only accept the inline form we sent. Never resolve a native URL or path.
func userMessage(raw json.RawMessage) (provider.UserMessage, provider.InputLayout, bool) {
	var zero provider.UserMessage
	var blocks []struct{ Type, Text, URL string }
	if json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 {
		return zero, nil, false
	}
	var parts []provider.InputBlock
	count := 0
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if block.Text == "" {
				return zero, nil, false
			}
			parts = append(parts, provider.InputBlock{Text: block.Text})
		case "image":
			if len(parts) == 0 || count >= media.MaxImages {
				return zero, nil, false
			}
			im, ok := inlineImage(block.URL)
			if !ok {
				return zero, nil, false
			}
			last := &parts[len(parts)-1]
			last.Images = append(last.Images, im)
			count++
		default:
			return zero, nil, false
		}
	}
	text, images, layout := provider.PackInput(parts)
	return provider.UserMessage{Text: text, ImageDigest: provider.DigestImages(images)}, layout, true
}

func inlineImage(url string) (provider.Image, bool) {
	mime, encoded, ok := strings.Cut(url, ";base64,")
	if !ok || !strings.HasPrefix(mime, "data:") || len(encoded) > base64.StdEncoding.EncodedLen(media.MaxBytes) {
		return provider.Image{}, false
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return provider.Image{}, false
	}
	return provider.Image{MIMEType: strings.TrimPrefix(mime, "data:"), Data: data}, true
}

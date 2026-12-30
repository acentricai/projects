package provider_test

import (
	"github.com/acentricai/projects/core/internal/provider"
	"reflect"
	"testing"
)

func TestInputBlocks(t *testing.T) {
	im := provider.Image{MIMEType: "image/png", Data: []byte("test")}
	parts := []provider.InputBlock{{Text: "α\n\nβ", Images: []provider.Image{im}}, {Text: "同"}, {Text: "同", Images: []provider.Image{im}}}
	text, images, layout := provider.PackInput(parts)
	blocks, err := layout.Split(text, images)
	if err != nil || len(blocks) != len(parts) {
		t.Fatal(blocks, err)
	}
	for i, b := range blocks {
		if b.Text != parts[i].Text || len(b.Images) != len(parts[i].Images) || len(b.Images) > 0 && !reflect.DeepEqual(b.Images, parts[i].Images) {
			t.Fatal(i, b)
		}
	}
	for _, bad := range []provider.InputLayout{layout[:1], layout[:2], {{TextBytes: 1}, {TextBytes: 1}}, {{TextBytes: -1}, {TextBytes: 1}}, {{TextBytes: len(parts[0].Text), ImageCount: -1}, {TextBytes: len("同")}}} {
		if _, err := bad.Split(text, images); err == nil {
			t.Fatal("accepted bad boundaries", bad)
		}
	}
	if _, err := layout.Split(text, images[:1]); err == nil {
		t.Fatal("missing image")
	}
	if _, err := layout.Split(text+"trailing", images); err == nil {
		t.Fatal("extra text")
	}
}

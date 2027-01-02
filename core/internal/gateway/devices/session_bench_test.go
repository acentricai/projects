package devices

import (
	"testing"

	"github.com/acentricai/projects/core/internal/gateway"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func benchDevices(b *testing.B) (*Devices, Device, string) {
	b.Helper()
	d := New(storetest.Open(b, gateway.Schema))
	key, err := d.NewKey("")
	if err != nil {
		b.Fatal(err)
	}
	dev, token, err := d.Pair(key.Key, "Laptop")
	if err != nil {
		b.Fatal(err)
	}
	return d, dev, token
}

func BenchmarkEnter(b *testing.B) {
	d, _, token := benchDevices(b)
	ctx := b.Context()
	b.ResetTimer()
	for b.Loop() {
		s, err := d.Enter(ctx, token)
		if err != nil {
			b.Fatal(err)
		}
		s.Leave()
	}
}

func BenchmarkEnterDevice(b *testing.B) {
	d, dev, _ := benchDevices(b)
	ctx := b.Context()
	b.ResetTimer()
	for b.Loop() {
		s, err := d.EnterDevice(ctx, dev.ID)
		if err != nil {
			b.Fatal(err)
		}
		s.Leave()
	}
}

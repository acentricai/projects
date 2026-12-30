package remote

import (
	"bytes"
	"io"
	"testing"
)

// Measure one upload's receive path, including many frames and short reads.
func BenchmarkReceiveChunks(b *testing.B) {
	var buf bytes.Buffer
	const size = 8 << 20
	if err := sendChunks(b.Context(), &buf, bytes.NewReader(make([]byte, size))); err != nil {
		b.Fatal(err)
	}
	if err := writeFrame(&buf, endFrame, nil); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(size)
	for b.Loop() {
		r := chunks{src: bytes.NewReader(buf.Bytes())}
		if n, err := io.Copy(io.Discard, &r); n != size || err != nil || r.err != io.EOF {
			b.Fatal(n, err, r.err)
		}
	}
}

func TestChunkFraming(t *testing.T) {
	// Check full and partial chunks against the original wire encoding.
	src := append(bytes.Repeat([]byte{0xab}, chunkSize), 1, 2, 3)
	var wire, want bytes.Buffer
	if err := sendChunks(t.Context(), &wire, bytes.NewReader(src)); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{src[:chunkSize], src[chunkSize:]} {
		if err := writeFrame(&want, dataFrame, data); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(wire.Bytes(), want.Bytes()) {
		t.Fatal("frame boundaries changed")
	}
	if err := writeFrame(&wire, endFrame, nil); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(&chunks{src: &wire})
	if err != nil || !bytes.Equal(got, src) {
		t.Fatalf("received %d bytes, error %v", len(got), err)
	}
}

func TestValueFraming(t *testing.T) {
	// Reuse the encoder for different sizes, including a frame above the
	// pool limit. Each value must retain the original CBOR wire encoding.
	for _, size := range []int{250, 1, chunkSize + 1, 17} {
		q := request{Op: "input", Input: bytes.Repeat([]byte{0xff}, size)}
		payload, err := enc.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		var want, got bytes.Buffer
		if err := writeFrame(&want, valueFrame, payload); err != nil {
			t.Fatal(err)
		}
		if err := writeValue(&got, q); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Bytes(), want.Bytes()) {
			t.Fatalf("encoding changed for %d bytes", size)
		}
	}
}

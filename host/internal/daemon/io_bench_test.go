//go:build darwin || linux

package daemon

import (
	"bytes"
	"os"
	"testing"
)

// Include counting the bytes as they pass through the stream writer.
// The recovery path only has the log on disk.
func BenchmarkLogSummary(b *testing.B) {
	path := b.TempDir() + "/combined.log"
	data := bytes.Repeat([]byte("message\n"), 2<<20)
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}
	for _, mode := range []string{"capture", "recovery"} {
		b.Run(mode, func(b *testing.B) {
			for b.Loop() {
				var counts logCounts
				if mode == "capture" {
					for pos := 0; pos < len(data); pos += 32 << 10 {
						counts.add(data[pos : pos+(32<<10)])
					}
				}
				result, err := summarize(path, counts)
				if err != nil || result.Bytes != int64(len(data)) || result.Lines != 2<<20 {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkScrollback(b *testing.B) {
	var scroll scrollBuffer
	chunk := make([]byte, 4096)
	b.SetBytes(int64(len(chunk)))
	for b.Loop() {
		scroll.write(chunk)
	}
}

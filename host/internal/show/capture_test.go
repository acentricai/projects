package show

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/acentricai/projects/internal/link/show"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testPNG(t *testing.T, width int) []byte {
	t.Helper()
	var b bytes.Buffer
	must(t, png.Encode(&b, image.NewGray(image.Rect(0, 0, width, 2))))
	return b.Bytes()
}

func TestInvalidBatch(t *testing.T) {
	src, dir := t.TempDir(), t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(src, name)
		must(t, os.WriteFile(p, data, 0600))
		return p
	}
	data := testPNG(t, 2)
	// Detect the content, even when the extension is misleading.
	good := write("photo.jpg", data)
	large := write("large", nil)
	must(t, os.Truncate(large, show.MaxBytes+1))
	pipe := filepath.Join(src, "pipe")
	must(t, syscall.Mkfifo(pipe, 0600))
	for _, bad := range []string{
		"", filepath.Join(src, "missing"), src, pipe, large,
		write("empty", nil), write("not.png", []byte("text")), write("broken", data[:len(data)-6]),
		write("dimensions", testPNG(t, 8001)), write("vector", []byte("<svg/>")),
	} {
		if err := Capture(dir, []string{good, bad}); err == nil {
			t.Errorf("accepted bad input %q", bad)
		}
		entries, err := os.ReadDir(dir)
		must(t, err)
		if len(entries) != 0 {
			t.Fatalf("left partial batch for %q", bad)
		}
	}
	must(t, Capture(dir, []string{good}))
	must(t, os.Remove(good))
	saved, err := os.ReadFile(filepath.Join(dir, ".tools-show-01", "01.png"))
	must(t, err)
	if !bytes.Equal(saved, data) {
		t.Fatal("image bytes changed")
	}
}

func TestCaptureLimits(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(t.TempDir(), "image")
	must(t, os.WriteFile(src, testPNG(t, 1), 0600))
	for range show.MaxImages {
		must(t, Capture(dir, []string{src}))
	}
	if err := Capture(dir, []string{src}); err == nil || !strings.Contains(err.Error(), "16 images") {
		t.Fatalf("did not enforce total count: %v", err)
	}
	var used show.Budget
	must(t, used.Add(show.MaxBytes))
	must(t, used.Add(show.MaxBytes))
	if err := used.Add(1); err == nil {
		t.Fatal("total budget exceeded")
	}
}

func TestPrivateResultsOnly(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	src := filepath.Join(t.TempDir(), "image")
	must(t, os.WriteFile(src, testPNG(t, 1), 0600))
	link := filepath.Join(dir, ".tools-show-01")
	must(t, os.Symlink(other, link))
	for _, bad := range []string{"", "relative", "/", link, dir} {
		if err := Capture(bad, []string{src}); err == nil {
			t.Fatalf("accepted result directory %q", bad)
		}
	}
	entries, err := os.ReadDir(other)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("wrote through symlink")
	}
}

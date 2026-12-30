package link

import (
	"io/fs"
	"testing"
)

func TestMachineAndPorts(t *testing.T) {
	wantValid(t, MachineID("office").Validate())
	wantInvalid(t, MachineID("").Validate())
	wantValid(t, ValidatePort(1))
	wantValid(t, ValidatePort(65535))
	wantInvalid(t, ValidatePort(0))
}

func TestFiles(t *testing.T) {
	for _, path := range []string{"/", "~", "~/x", "/home/user/a b"} {
		wantValid(t, ValidatePath(path))
	}
	for _, path := range []string{"", ".", "file", "~someone/file", "/sensitive\x00"} {
		wantInvalid(t, ValidatePath(path))
	}
	dir := FileInfo{Mode: fs.ModeDir | 0755}
	link := FileInfo{Mode: fs.ModeSymlink, LinkTarget: "../dir"}
	if !dir.IsDir() || dir.IsSymlink() || link.IsDir() || !link.IsSymlink() {
		t.Fatal("entry kind must be determined by the entry's own mode")
	}
}

func TestTerminal(t *testing.T) {
	wantValid(t, TerminalID("session").Validate())
	wantInvalid(t, TerminalID(" ").Validate())
	var opts TerminalOptions
	wantValid(t, opts.Validate())
	if got := opts.InitialSize(); got != (TerminalSize{Cols: 80, Rows: 24}) {
		t.Fatalf("default size = %+v", got)
	}
	wantInvalid(t, TerminalSize{}.Validate())
	wantInvalid(t, TerminalOptions{Size: TerminalSize{Rows: 1}}.Validate())
	wantInvalid(t, TerminalOptions{Command: "sensitive\x00"}.Validate())
	wantInvalid(t, TerminalOptions{Env: map[string]string{"TOKEN": "sensitive\x00"}}.Validate())
	opts.Size = TerminalSize{Cols: 132, Rows: 43}
	wantValid(t, opts.Validate())
	if opts.InitialSize() != opts.Size {
		t.Fatal("explicit dimensions changed")
	}
}

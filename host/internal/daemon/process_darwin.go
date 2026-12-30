package daemon

import (
	"bytes"
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// processEnv reads a variable from the environment a process started with.
// It fails for a process this user may not inspect.
func processEnv(pid int, name string) (string, bool) {
	// The kernel returns the argument count, the executable path, padding,
	// the arguments and then the environment, each NUL-terminated.
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(data) < 4 {
		return "", false
	}
	args := int(binary.NativeEndian.Uint32(data))
	_, rest, ok := bytes.Cut(data[4:], []byte{0})
	if !ok {
		return "", false
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for ; args > 0; args-- {
		if _, rest, ok = bytes.Cut(rest, []byte{0}); !ok {
			return "", false
		}
	}
	return findEnv(rest, name)
}

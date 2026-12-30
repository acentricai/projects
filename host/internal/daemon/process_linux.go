package daemon

import (
	"os"
	"strconv"
)

// processEnv reads a variable from the environment a process started with.
// It fails for a process this user may not inspect.
func processEnv(pid int, name string) (string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return "", false
	}
	return findEnv(data, name)
}

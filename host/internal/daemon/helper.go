//go:build darwin || linux

package daemon

import "os"

// RunHelper handles the supervisor child process of an embedded daemon.
// Call it at the start of main, before parsing arguments or opening
// application state. If handled is true, exit with the returned error status.
// Use OpenEmbedded to run the supervisor with this executable.
func RunHelper() (handled bool, err error) {
	if len(os.Args) == 2 && os.Args[1] == "__supervise" {
		return true, Supervise()
	}
	return false, nil
}

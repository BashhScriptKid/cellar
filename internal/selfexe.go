package internal

import "os"

// SelfExecutable is the binary to re-exec for work that needs a fresh process (a
// mount daemon, a session inside a namespace).
//
// CELLAR_SELF points it somewhere else, which is how a test drives the real
// re-exec path instead of the test binary's own, and how a caller can run the
// pool from a binary that is not on its PATH.
func SelfExecutable() string {
	if exe := os.Getenv("CELLAR_SELF"); exe != "" {
		return exe
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "/proc/self/exe"
}

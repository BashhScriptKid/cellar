package internal

import (
	"fmt"
	"os"
	"path/filepath"
)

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

// RuntimePath is where one-shot state lives: session directories, the mount
// daemon's pid, the probe. It is never inside the pool, because none of it is
// pool state — it is a copy of something, or a handle on a running process.
func RuntimePath(cfh CellarFH, sub ...string) string {
	base := cfh.RuntimeDir
	if base == "" {
		if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
			base = filepath.Join(xdg, "cellar")
		} else {
			base = filepath.Join(os.TempDir(), fmt.Sprintf("cellar-%d", os.Getuid()))
		}
	}
	return filepath.Join(append([]string{base}, sub...)...)
}

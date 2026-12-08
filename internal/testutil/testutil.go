// Package testutil holds the fixtures every package's tests need: a throwaway
// pool, prefix and runner skeletons, file and symlink helpers, output capture.
//
// It is a normal package rather than a _test.go file because a _test.go file is
// only compiled for the package in its own directory, so fixtures written that
// way get copied into every package (which is exactly what this replaces).
//
// Nothing here is linked into the cellar binary: only _test.go files import it.
package testutil

import (
	"io"
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"Cellar/internal/cfh"
)

// NewPool builds a throwaway pool and points the environment at it, returning
// the pool root. Callers do `internal.NewCellarFH(testutil.NewPool(t))`.
//
// WIN_ROOT is set so code that reads it (the CLI dispatch, manifest resolution)
// agrees with the returned path, and HOME is redirected so checks against
// ~/.wine and the wine guard cannot depend on the machine running the tests.
//
// This package does not import Cellar/internal: package-internal tests import
// testutil, so that would close a cycle. It does import Cellar/internal/cfh, which
// is a leaf, precisely so the fixture pool has the same shape as a real one. Test
// packages that want a CellarFH wrap NewPool themselves (mustPool in each).
func NewPool(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	home := filepath.Join(root, "_home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WIN_ROOT", root)
	t.Setenv("HOME", home)

	// The whole Cellar File Hierarchy: a fixture is a real pool, so a test that
	// asserts "nothing changed" measures the thing it means to measure rather than
	// the fixture growing its own skeleton.
	for _, dir := range cfh.Dirs {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// the guard wrapper `verify` expects to find
	guard := filepath.Join(home, ".local", "bin", "wine")
	if err := os.MkdirAll(filepath.Dir(guard), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(guard, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	return root
}

// CurrentUser is the account name Wine would use for this machine.
func CurrentUser(t *testing.T) string {
	t.Helper()
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return ""
}

// MakePrefix turns dir into something internal.IsWinePrefix accepts: a hive
// pair, drive_c with a system32, dosdevices, and a user profile.
func MakePrefix(t *testing.T, dir string) {
	t.Helper()
	for _, sub := range []string{
		"drive_c/windows/system32",
		"dosdevices",
	} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if name := CurrentUser(t); name != "" {
		if err := os.MkdirAll(filepath.Join(dir, "drive_c/users", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	WriteFile(t, filepath.Join(dir, "system.reg"), "WINE REGISTRY Version 2\n#arch=win64\n")
	WriteFile(t, filepath.Join(dir, "user.reg"), "WINE REGISTRY Version 2\n#arch=win64\n")
}

// MakeRunner writes stub wine binaries under System/Wine/<version>/bin and
// returns the runner path relative to the pool root, as manifests store it.
func MakeRunner(t *testing.T, root, version string) string {
	t.Helper()
	rel := filepath.ToSlash(filepath.Join("System/Wine", version))
	bin := filepath.Join(root, "System/Wine", version, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wine", "wineboot", "wineserver"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return rel
}

// WriteFile creates parent directories as needed.
func WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// WriteBlob writes size bytes derived from seed, so two calls with the same
// seed produce identical files and different seeds produce different ones.
func WriteBlob(t *testing.T, path string, size int, seed byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, size)
	for i := range data {
		data[i] = seed + byte(i%251)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// ReadFile reads a file the test expects to exist.
func ReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// SymlinkOrSkip creates a symlink, skipping the test on filesystems that
// cannot (some CI mounts, FAT).
func SymlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

// CaptureStdout runs fn with os.Stdout redirected and returns what it wrote.
func CaptureStdout(t *testing.T, fn func()) string {
	t.Helper()
	return capture(t, &os.Stdout, fn)
}

// CaptureStderr runs fn with os.Stderr redirected and returns what it wrote.
func CaptureStderr(t *testing.T, fn func()) string {
	t.Helper()
	return capture(t, &os.Stderr, fn)
}

func capture(t *testing.T, target **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	orig := *target
	*target = w
	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		done <- string(data)
	}()

	fn()

	_ = w.Close()
	*target = orig
	return <-done
}

// Hive writes a minimal Wine .reg file with one key and its values.
//
// Key names are backslash-escaped exactly as canonical output writes them; a
// single backslash would be swallowed by the parser's escape handling.
func Hive(t *testing.T, path, key string, values map[string]string) {
	t.Helper()
	body := "WINE REGISTRY Version 2\n#arch=win64\n\n[" +
		escapeKey(key) + "] 1700000000\n"
	for _, name := range sortedNames(values) {
		body += `"` + name + `"=` + values[name] + "\n"
	}
	WriteFile(t, path, body)
}

func escapeKey(key string) string {
	out := make([]byte, 0, len(key))
	for i := 0; i < len(key); i++ {
		if key[i] == '\\' {
			out = append(out, '\\', '\\')
			continue
		}
		out = append(out, key[i])
	}
	return string(out)
}

func sortedNames(values map[string]string) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	return names
}

// PoolSnapshot fingerprints every path under root: mode, symlink target and
// file content. Used to assert that a dry run changed nothing at all.
func PoolSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	seen := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		entry := info.Mode().String()
		if info.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(path)
			entry += " -> " + target
		} else if !d.IsDir() {
			if data, readErr := os.ReadFile(path); readErr == nil {
				entry += " " + string(data)
			}
		}
		seen[rel] = entry
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return seen
}

// DiffSnapshots lists the differences between two snapshots, empty when the
// tree is unchanged.
func DiffSnapshots(before, after map[string]string) []string {
	var diffs []string
	for k, v := range after {
		if prev, ok := before[k]; !ok {
			diffs = append(diffs, "created: "+k)
		} else if prev != v {
			diffs = append(diffs, "changed: "+k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			diffs = append(diffs, "removed: "+k)
		}
	}
	return diffs
}

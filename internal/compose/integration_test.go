//go:build linux

package compose

import (
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"Cellar/internal"
	"Cellar/internal/migrate"
	"Cellar/internal/run"
	"Cellar/internal/testutil"
)

// This is the only test that starts Wine. It composes a prefix for real, writes to
// it through a session, captures the result, rebuilds, and proves the write
// survived. Everything slow and everything that needs a runtime lives here, which
// is why it is opt-in:
//
//	make compose_test       # this package only
//	make deep_test          # everything, with these included
//
// The default suite must stay runnable on a machine with no Wine at all, so this
// skips unless CELLAR_TEST_WINE is set.
func requireWine(t *testing.T) (internal.CellarFH, string) {
	t.Helper()
	if os.Getenv("CELLAR_TEST_WINE") == "" {
		t.Skip("integration: set CELLAR_TEST_WINE=1 (or run make compose_test)")
	}

	// The pool is throwaway; the runner is the real one, linked in so it is inside
	// the pool the way a composed pool expects.
	runnerRoot := os.Getenv("CELLAR_TEST_RUNNER")
	if runnerRoot == "" {
		matches, _ := filepath.Glob("/Windows/System/Wine/*/bin/wine")
		if len(matches) == 0 {
			t.Skip("integration: no Wine runner under /Windows/System/Wine")
		}
		sort.Strings(matches)
		runnerRoot = filepath.Dir(filepath.Dir(matches[len(matches)-1]))
	}
	if _, err := os.Stat(filepath.Join(runnerRoot, "bin/wine")); err != nil {
		t.Skipf("integration: runner %s has no bin/wine", runnerRoot)
	}

	// A session re-execs this binary as __mount-session and __wine-flush. Under
	// `go test` that would be the test binary, which would run the tests again —
	// so point the re-exec at a real build.
	binary := filepath.Join(t.TempDir(), "cellar")
	build := exec.Command("go", "build", "-o", binary, "../..")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build cellar for the session re-exec: %v", err)
	}
	t.Setenv("CELLAR_SELF", binary)

	cfh := mustPool(t)
	link := filepath.Join(cfh.System, "Wine", "test")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(runnerRoot, link); err != nil {
		t.Fatal(err)
	}
	return cfh, "System/Wine/test"
}

func currentUser(t *testing.T) string {
	t.Helper()
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "tester"
}

// The loop that matters: compose, write through a session, capture, rebuild, and
// find the write still there. If this passes, a prefix is genuinely rebuildable.
func TestIntegrationComposeSessionCaptureRebuild(t *testing.T) {
	cfh, runner := requireWine(t)

	m := internal.NewManifest(cfh, "it", runner)
	m.Arch = "win64"
	m.WineUser = currentUser(t)
	// The session's writes are folded under Support/Applications/Registries/<key>/,
	// and compose replays a fragment only for an app the manifest declares. So the
	// write goes through a declared app, which is how a real prefix works: adopt or
	// compose put the app in the manifest first.
	m.Apps = []internal.ManifestApp{{
		Name:   "reg",
		Path:   "Applications/reg",
		Exe:    "reg.exe",
		Parent: ".", // an app that lives at the drive root, not in Program Files
	}}
	testutil.WriteFile(t, filepath.Join(cfh.Applications, "reg", "reg.exe"), "not really a PE")
	if err := m.Save(filepath.Join(cfh.Manifests, "it.toml")); err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(cfh.Prefixes, "it")
	// A wineserver that outlives a failed run keeps the prefix's kernel objects and
	// makes the next run look like it is already busy. Start from a quiet one.
	killWineserver(t, runner, cfh)
	t.Cleanup(func() { killWineserver(t, runner, cfh) })

	t.Log("composing a real prefix (this is the slow part)")
	if err := Run(cfh, Options{Name: "it"}); err != nil {
		t.Fatalf("compose: %v", err)
	}
	for _, want := range []string{"system.reg", "user.reg"} {
		if !internal.FileExists(filepath.Join(prefix, want)) {
			t.Fatalf("compose did not produce %s", want)
		}
	}
	if !internal.DirExists(filepath.Join(prefix, "drive_c/windows/system32")) {
		t.Fatalf("compose produced no system32; prefix holds: %v", entriesOf(prefix))
	}
	meta, err := internal.LoadCoreMeta(cfh, "it")
	if err != nil {
		t.Fatalf("core metadata: %v", err)
	}
	if !meta.Fresh || meta.Wineboot == "" {
		t.Errorf("core is not a trusted fresh baseline: %+v", meta)
	}
	if !internal.CoreTrusted(cfh, "it") {
		t.Error("a freshly composed prefix has an untrusted core")
	}

	// A session writes one value. `reg` is a builtin, so this needs no payload.
	write := run.Options{
		Name: "it",
		App:  `C:\windows\system32\reg.exe`,
		Args: []string{"add", `HKCU\Software\CellarIT`, "/v", "marker", "/d", "session1", "/f"},
	}
	if err := run.Run(cfh, write); err != nil {
		t.Fatalf("run (write): %v", err)
	}

	fragment := filepath.Join(cfh.SupportApplicationsRegistries, "reg", "User.reg")
	if !internal.FileExists(fragment) {
		t.Fatalf("the session folded nothing into %s", fragment)
	}
	if body := testutil.ReadFile(t, fragment); !strings.Contains(body, "CellarIT") {
		t.Errorf("the fragment does not describe the write:\n%s", body)
	}

	t.Log("capturing: the write becomes part of what a rebuild restores")
	if _, err := migrate.CaptureRegistry(cfh, migrate.CaptureRegistryOptions{
		PrefixName: "it",
		PrefixDir:  prefix,
		Runner:     runner,
		Arch:       "win64",
	}); err != nil {
		t.Fatalf("capture: %v", err)
	}

	report := internal.InspectDrift(cfh, m, prefix)
	if report.IsPet() {
		t.Errorf("after capture the prefix is still a pet: %v", report.Reasons())
	}

	t.Log("rebuilding: the prefix is thrown away and rebuilt from the pool")
	if err := Run(cfh, Options{Name: "it", Rebuild: true}); err != nil {
		t.Fatalf("compose --rebuild: %v", err)
	}

	// Ask Wine, not the hive file: this is the value an app would read.
	read := run.Options{
		Name:    "it",
		App:     `C:\windows\system32\reg.exe`,
		Args:    []string{"query", `HKCU\Software\CellarIT`, "/v", "marker"},
		Discard: true,
	}
	out := captureRun(t, cfh, read)
	if !strings.Contains(out, "session1") {
		t.Errorf("the write did not survive the rebuild; reg query said:\n%s", out)
	}

	// And the hive on disk agrees, which is what a rebuild actually restored.
	userHive := testutil.ReadFile(t, filepath.Join(prefix, "user.reg"))
	if !strings.Contains(userHive, "CellarIT") {
		t.Errorf("user.reg has no CellarIT:\n%s", firstLines(userHive, 5))
	}
}

// captureRun runs a session and returns its stdout.
func captureRun(t *testing.T, cfh internal.CellarFH, opts run.Options) string {
	t.Helper()
	var buf strings.Builder
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	done := make(chan struct{})
	go func() {
		data, _ := io.ReadAll(r)
		buf.Write(data)
		close(done)
	}()
	runErr := run.Run(cfh, opts)
	_ = w.Close()
	os.Stdout = orig
	<-done
	if runErr != nil {
		// reg exits non-zero when a value is absent, which is an answer here, not a
		// failure: the assertion below is what decides.
		return buf.String() + "\n[run: " + runErr.Error() + "]"
	}
	return buf.String()
}

// killWineserver shuts down whichever wineserver belongs to this prefix, so a run
// that was interrupted does not look like a session that is still active.
func killWineserver(t *testing.T, runner string, cfh internal.CellarFH) {
	t.Helper()
	binary := filepath.Join(internal.ResolvePath(cfh, runner), "bin/wineserver")
	if _, err := os.Stat(binary); err != nil {
		return
	}
	cmd := exec.Command(binary, "-k")
	cmd.Env = append(os.Environ(), "WINEPREFIX="+filepath.Join(cfh.Prefixes, "it"), "WINEDEBUG=-all")
	_ = cmd.Run()
}

// entriesOf lists a directory, for failure messages that have to explain a prefix.
func entriesOf(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{err.Error()}
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

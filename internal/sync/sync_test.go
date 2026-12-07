package sync

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
)

func nlink(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no stat_t for %s", path)
	}
	return st.Nlink
}

// TestRunDedupesButNeverLinksTheRunner is the Go counterpart of the shell
// regression: dedupe hardlinked a runner builtin into a prefix's system32, so a
// later wineboot wrote its own PE modules through the hardlink into the runtime
// and every process died in the loader.
func TestRunDedupesButNeverLinksTheRunner(t *testing.T) {
	cfh := mustPool(t)
	runnerLib := filepath.Join(cfh.System, "Wine/11.18/lib/wine/x86_64-windows")
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	// the runner builtin and an identical copy inside the prefix
	testutil.WriteBlob(t, filepath.Join(runnerLib, "ntdll.dll"), 200_000, 7)
	testutil.WriteBlob(t, filepath.Join(prefix, "drive_c/windows/system32/ntdll.dll"), 200_000, 7)

	// genuine duplicates that should be linked
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "A/lib/foo.dll"), 120_000, 42)
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "B/lib/foo.dll"), 120_000, 42)
	testutil.WriteBlob(t, filepath.Join(prefix, "drive_c/windows/system32/foo.dll"), 120_000, 42)

	// same size, different content: must NOT be linked
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "C/lib/bar.dll"), 120_000, 99)

	opts := DefaultOptions()
	opts.Apply = true
	opts.RefreshPrefixes = false

	if err := Run(cfh, opts); err != nil {
		t.Fatalf("sync: %v", err)
	}

	if got := nlink(t, filepath.Join(cfh.Applications, "A/lib/foo.dll")); got != 3 {
		t.Errorf("foo.dll nlink = %d, want 3 (collapsed across A, B and the prefix)", got)
	}
	if got := nlink(t, filepath.Join(cfh.Applications, "C/lib/bar.dll")); got != 1 {
		t.Errorf("bar.dll nlink = %d: same size but different content must stay separate", got)
	}
	for _, p := range []string{
		filepath.Join(runnerLib, "ntdll.dll"),
		filepath.Join(prefix, "drive_c/windows/system32/ntdll.dll"),
	} {
		if got := nlink(t, p); got != 1 {
			t.Errorf("%s nlink = %d: the runner must never be hardlinked", filepath.Base(p), got)
		}
	}

	// idempotent
	before := nlink(t, filepath.Join(cfh.Applications, "A/lib/foo.dll"))
	if err := Run(cfh, opts); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if got := nlink(t, filepath.Join(cfh.Applications, "A/lib/foo.dll")); got != before {
		t.Errorf("second run changed link counts: %d -> %d", before, got)
	}
}

func TestRunDryRunChangesNothing(t *testing.T) {
	cfh := mustPool(t)
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "A/lib/foo.dll"), 120_000, 1)
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "B/lib/foo.dll"), 120_000, 1)

	opts := DefaultOptions()
	opts.Apply = false
	opts.RefreshPrefixes = false

	if err := Run(cfh, opts); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	for _, p := range []string{
		filepath.Join(cfh.Applications, "A/lib/foo.dll"),
		filepath.Join(cfh.Applications, "B/lib/foo.dll"),
	} {
		if got := nlink(t, p); got != 1 {
			t.Errorf("dry run linked %s (nlink=%d)", p, got)
		}
	}
}

func TestRunRespectsMinSizeAndExtensions(t *testing.T) {
	cfh := mustPool(t)
	// below the default 4096 floor
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "A/tiny.dll"), 100, 1)
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "B/tiny.dll"), 100, 1)
	// right extension, big enough
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "A/big.dll"), 8192, 2)
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "B/big.dll"), 8192, 2)
	// not a scanned extension
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "A/notes.txt"), 8192, 3)
	testutil.WriteBlob(t, filepath.Join(cfh.Applications, "B/notes.txt"), 8192, 3)

	opts := DefaultOptions()
	opts.Apply = true
	opts.RefreshPrefixes = false
	if err := Run(cfh, opts); err != nil {
		t.Fatalf("sync: %v", err)
	}

	if got := nlink(t, filepath.Join(cfh.Applications, "A/tiny.dll")); got != 1 {
		t.Errorf("a file below --min-size was linked")
	}
	if got := nlink(t, filepath.Join(cfh.Applications, "A/big.dll")); got != 2 {
		t.Errorf("big.dll nlink = %d, want 2", got)
	}
	if got := nlink(t, filepath.Join(cfh.Applications, "A/notes.txt")); got != 1 {
		t.Errorf("a non-scanned extension was linked")
	}
}

func TestRunSkipsReadOnlyTrees(t *testing.T) {
	cfh := mustPool(t)
	testutil.WriteBlob(t, filepath.Join(cfh.System, "Visual CXX/x64/msvcp140.dll"), 8192, 5)
	testutil.WriteBlob(t, filepath.Join(cfh.System, "Visual CXX/x86/msvcp140.dll"), 8192, 5)

	ro := filepath.Join(cfh.System, "Visual CXX")
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })

	opts := DefaultOptions()
	opts.Apply = true
	opts.RefreshPrefixes = false
	if err := Run(cfh, opts); err != nil {
		t.Fatalf("sync over a read-only tree: %v", err)
	}

	if got := nlink(t, filepath.Join(ro, "x64/msvcp140.dll")); got != 1 {
		t.Errorf("read-only tree was modified (nlink=%d)", got)
	}
}

func TestNormalizeExtensions(t *testing.T) {
	got := normalizeExtensions([]string{"DLL", ".exe", " ", "dll", "ttf"})
	for _, want := range []string{".dll", ".exe", ".ttf"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("expected 3 normalised extensions, got %d: %v", len(got), got)
	}
	if len(normalizeExtensions(nil)) != 0 {
		t.Error("nil extensions should normalise to an empty set")
	}
}

func TestValidation(t *testing.T) {
	cfh := mustPool(t)

	opts := DefaultOptions()
	opts.MinSize = -1
	if err := Run(cfh, opts); err == nil {
		t.Error("negative --min-size accepted")
	}

	opts = DefaultOptions()
	opts.Extensions = []string{" ", ""}
	if err := Run(cfh, opts); err == nil {
		t.Error("empty --extensions accepted")
	}

	// --no-dedupe with no extensions must not complain
	opts = DefaultOptions()
	opts.Dedupe = false
	opts.Extensions = nil
	opts.RefreshPrefixes = false
	if err := Run(cfh, opts); err != nil {
		t.Errorf("--no-dedupe with no extensions failed: %v", err)
	}
}

func TestIsWineRuntimeDir(t *testing.T) {
	yes := []string{
		"/p/System/Wine/11.18/lib/wine",
		"/p/System/Wine/11.18/lib32/wine",
		"/p/System/Wine/11.18/lib64/wine",
	}
	no := []string{
		"/p/System/Wine/11.18/lib/wine/x86_64-windows",
		"/p/System/Wine/11.18/bin",
		"/p/Prefixes/demo/drive_c/windows/system32",
		"/p/wine",
	}
	for _, p := range yes {
		if !isWineRuntimeDir(p) {
			t.Errorf("%s should be recognised as a runtime dir", p)
		}
	}
	for _, p := range no {
		if isWineRuntimeDir(p) {
			t.Errorf("%s should not be a runtime dir", p)
		}
	}
}

func TestBuildTrees(t *testing.T) {
	cfh := mustPool(t)
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))
	if err := os.MkdirAll(filepath.Join(cfh.Prefixes, "demo/drive_c/windows/syswow64"), 0o755); err != nil {
		t.Fatal(err)
	}
	// a directory that is not a prefix must not contribute trees
	if err := os.MkdirAll(filepath.Join(cfh.Prefixes, "stray/drive_c/windows/system32"), 0o755); err != nil {
		t.Fatal(err)
	}

	trees := buildTrees(cfh, DefaultOptions())
	want := map[string]bool{
		filepath.Join(cfh.Prefixes, "demo/drive_c/windows/system32"): true,
		filepath.Join(cfh.Prefixes, "demo/drive_c/windows/syswow64"): true,
		cfh.System:       true,
		cfh.Applications: true,
	}
	for _, got := range trees {
		if !want[got] {
			t.Errorf("unexpected tree %s", got)
		}
	}
	for w := range want {
		found := false
		for _, got := range trees {
			if got == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing tree %s (got %v)", w, trees)
		}
	}

	// --no-apps drops the Applications tree
	opts := DefaultOptions()
	opts.IncludeApps = false
	for _, got := range buildTrees(cfh, opts) {
		if got == cfh.Applications {
			t.Error("Applications tree included despite IncludeApps=false")
		}
	}
}

func TestHashFile(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	c := filepath.Join(dir, "c")
	testutil.WriteBlob(t, a, 8192, 1)
	testutil.WriteBlob(t, b, 8192, 1)
	testutil.WriteBlob(t, c, 8192, 2)

	ha, err := hashFile(a)
	if err != nil {
		t.Fatalf("hashFile: %v", err)
	}
	hb, _ := hashFile(b)
	hc, _ := hashFile(c)
	if ha != hb {
		t.Error("identical files hashed differently")
	}
	if ha == hc {
		t.Error("different files hashed identically")
	}
	if _, err := hashFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("hashing a missing file returned no error")
	}
}

func TestRefreshPrefixesSkipsLauncherAndEmptyManifests(t *testing.T) {
	cfh := mustPool(t)

	// launcher manifests must not be refreshed by sync
	launcher := internal.NewManifest(cfh, "osu", "System/Wine/11.18")
	launcher.Launcher = "/usr/bin/osu-wine"
	if err := launcher.Save(filepath.Join(cfh.Manifests, "osu.toml")); err != nil {
		t.Fatal(err)
	}

	// a manifest with no components has no payload to refresh
	empty := internal.NewManifest(cfh, "empty", "System/Wine/11.18")
	if err := empty.Save(filepath.Join(cfh.Manifests, "empty.toml")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"osu", "empty"} {
		m, err := internal.LoadManifestByArg(cfh, name)
		if err != nil {
			t.Fatal(err)
		}
		if manifestHasPayload(m) {
			t.Errorf("%s should have no payload to refresh", name)
		}
	}

	withApps := internal.NewManifest(cfh, "withapps", "System/Wine/11.18")
	withApps.Apps = []internal.ManifestApp{{Name: "X", Path: "Applications/X", Exe: "x.exe"}}
	if !manifestHasPayload(withApps) {
		t.Error("a manifest with apps should need a refresh")
	}
}

// mustPool builds a throwaway pool and its layout handle.
func mustPool(t *testing.T) internal.CellarFH {
	t.Helper()
	cfh, err := internal.NewCellarFH(testutil.NewPool(t))
	if err != nil {
		t.Fatalf("NewCellarFH: %v", err)
	}
	return cfh
}

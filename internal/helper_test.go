package internal

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"Cellar/internal/testutil"
	"strings"
)

// newTestFH builds a CellarFH over a throwaway root and creates the directory
// skeleton the pool expects. Nothing here ever touches a real pool.
// makePrefix creates the minimum a Wine prefix needs to be recognised.
func TestNewCellarFH(t *testing.T) {
	root := testutil.NewPool(t)
	cfh, err := NewCellarFH(root)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"Root":         root,
		"Prefixes":     filepath.Join(root, "Prefixes"),
		"Manifests":    filepath.Join(root, "Prefixes/.manifests"),
		"System":       filepath.Join(root, "System"),
		"Applications": filepath.Join(root, "Applications"),
		"Support":      filepath.Join(root, "Support"),
		"User":         filepath.Join(root, "User"),
	}
	got := map[string]string{
		"Root":         cfh.Root,
		"Prefixes":     cfh.Prefixes,
		"Manifests":    cfh.Manifests,
		"System":       cfh.System,
		"Applications": cfh.Applications,
		"Support":      cfh.Support,
		"User":         cfh.User,
	}
	for k, v := range want {
		if got[k] != filepath.Clean(v) {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	if fromEnv, _ := NewCellarFH(""); os.Getenv("WIN_ROOT") != "" && fromEnv.Root != os.Getenv("WIN_ROOT") {
		t.Errorf("empty root should fall back to WIN_ROOT, got %q", fromEnv.Root)
	}
}

// An explicit root wins over /Windows. Silently substituting the default would
// point a sandboxed test — or a mistyped --root — at the live pool.
func TestNewCellarFHKeepsAnExplicitRoot(t *testing.T) {
	root := testutil.NewPool(t)
	cfh, err := NewCellarFH(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfh.Root != root {
		t.Fatalf("root = %q, want the one given (%q)", cfh.Root, root)
	}
	if cfh.Root == "/Windows" {
		t.Fatal("an explicit root was replaced by /Windows")
	}
}

func TestNewCellarFHRejectsAMissingPool(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	if _, err := NewCellarFH(missing); err == nil {
		t.Fatal("a nonexistent pool must be an error, not a silent default")
	} else if !strings.Contains(err.Error(), missing) {
		t.Errorf("the error should name the path, got %v", err)
	}
}

// A file where the pool should be is an error too: the layout cannot work.
func TestNewCellarFHRejectsAFileAsPool(t *testing.T) {
	notAPool := filepath.Join(t.TempDir(), "pool")
	if err := os.WriteFile(notAPool, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCellarFH(notAPool); err == nil {
		t.Fatal("a regular file as pool root must be rejected")
	}
}

func TestIsWinePrefix(t *testing.T) {
	cfh := mustPool(t)
	good := filepath.Join(cfh.Prefixes, "good")
	testutil.MakePrefix(t, good)
	if !IsWinePrefix(good) {
		t.Error("a prefix with system.reg and drive_c was not recognised")
	}

	// drive_c but no hive at all
	half := filepath.Join(cfh.Prefixes, "half")
	if err := os.MkdirAll(filepath.Join(half, "drive_c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if IsWinePrefix(half) {
		t.Error("a directory without system.reg was accepted")
	}

	// system.reg as a directory, not a file
	weird := filepath.Join(cfh.Prefixes, "weird")
	if err := os.MkdirAll(filepath.Join(weird, "system.reg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(weird, "drive_c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if IsWinePrefix(weird) {
		t.Error("a directory named system.reg was accepted as a hive")
	}

	if IsWinePrefix(filepath.Join(cfh.Prefixes, "nope")) {
		t.Error("missing directory accepted")
	}
}

func TestResolvePathAndSubPath(t *testing.T) {
	cfh := mustPool(t)

	if got := ResolvePath(cfh, "/abs/path"); got != "/abs/path" {
		t.Errorf("absolute path was rewritten: %q", got)
	}
	if got := ResolvePath(cfh, ""); got != "" {
		t.Errorf("empty path = %q", got)
	}
	if got := ResolvePath(cfh, "Applications/App"); got != filepath.Join(cfh.Root, "Applications/App") {
		t.Errorf("relative path = %q", got)
	}

	cases := []struct {
		base, target string
		wantRel      string
		wantOK       bool
	}{
		{"/pool", "/pool/app", "app", true},
		{"/pool", "/pool/a/b", "a/b", true},
		{"/pool", "/pool", "", false},         // self is not a subpath
		{"/pool", "/pool/app/..", "", false},  // escapes via ..
		{"/pool", "/other/app", "", false},    // sibling root
		{"/pool", "/pool/app2", "app2", true}, // prefix-sharing sibling is a child
	}
	for _, c := range cases {
		rel, ok := SubPath(c.base, c.target)
		if ok != c.wantOK || rel != c.wantRel {
			t.Errorf("SubPath(%q,%q) = (%q,%v), want (%q,%v)", c.base, c.target, rel, ok, c.wantRel, c.wantOK)
		}
	}
}

func TestAllPrefixNames(t *testing.T) {
	cfh := mustPool(t)

	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "beta"))
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "alpha"))
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "gamma.toml"), "")
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "beta.toml"), "") // also a prefix
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "notes.txt"), "") // wrong extension
	if err := os.MkdirAll(filepath.Join(cfh.Prefixes, "not-a-prefix"), 0o755); err != nil {
		t.Fatal(err)
	}

	names, err := AllPrefixNames(cfh)
	if err != nil {
		t.Fatalf("AllPrefixNames: %v", err)
	}
	want := []string{"alpha", "beta", "gamma"}
	if !slices.Equal(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}
}

func TestEnsureEmptyOrAbsent(t *testing.T) {
	dir := t.TempDir()

	absent := filepath.Join(dir, "absent")
	if err := EnsureEmptyOrAbsent(absent); err != nil {
		t.Errorf("absent path rejected: %v", err)
	}

	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsureEmptyOrAbsent(empty); err != nil {
		t.Errorf("empty dir rejected: %v", err)
	}

	full := filepath.Join(dir, "full")
	testutil.WriteFile(t, filepath.Join(full, "f"), "x")
	if err := EnsureEmptyOrAbsent(full); err == nil {
		t.Error("non-empty dir accepted")
	}

	file := filepath.Join(dir, "file")
	testutil.WriteFile(t, file, "x")
	if err := EnsureEmptyOrAbsent(file); err == nil {
		t.Error("regular file accepted as a destination")
	}
}

func TestResolveCanonicalHandlesMissingLeaf(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	// one missing leaf below an existing parent: resolved
	got, err := ResolveCanonical(filepath.Join(link, "leaf"))
	if err != nil {
		t.Fatalf("ResolveCanonical: %v", err)
	}
	if want := filepath.Join(target, "leaf"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// CHARACTERISATION, not endorsement: the doc comment says this behaves like
	// `readlink -m`, but a *nested* missing path is returned unresolved because
	// EvalSymlinks is only retried once on the immediate parent. Recorded here
	// so a future fix is a deliberate change with a failing test, not a surprise.
	got, err = ResolveCanonical(filepath.Join(link, "does", "not", "exist"))
	if err != nil {
		t.Fatalf("ResolveCanonical: %v", err)
	}
	if want := filepath.Join(link, "does", "not", "exist"); got != want {
		t.Errorf("current behaviour changed: got %q, want %q (see comment)", got, want)
	}
}

func TestDirApparentSize(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, filepath.Join(dir, "a"), "12345")
	testutil.WriteFile(t, filepath.Join(dir, "sub/b"), "123")
	// directory entries count too (like `du --apparent-size`), so assert the
	// payload floor and that a bigger file grows the total
	base := DirApparentSize(dir)
	if base < 8 {
		t.Fatalf("DirApparentSize = %d, want at least the 8 payload bytes", base)
	}
	testutil.WriteFile(t, filepath.Join(dir, "c"), "0123456789")
	if grown := DirApparentSize(dir); grown != base+10 {
		t.Errorf("adding 10 bytes changed the total by %d", grown-base)
	}
	if got := DirApparentSize(filepath.Join(dir, "missing")); got != 0 {
		t.Errorf("missing dir size = %d, want 0", got)
	}
}

func TestDetectWineArch(t *testing.T) {
	cfh := mustPool(t)

	fromReg := filepath.Join(cfh.Prefixes, "fromreg")
	testutil.MakePrefix(t, fromReg)
	testutil.WriteFile(t, filepath.Join(fromReg, "system.reg"), "WINE REGISTRY Version 2\n#arch=win32\n")
	if got := DetectWineArch(fromReg); got != "win32" {
		t.Errorf("arch from system.reg = %q, want win32", got)
	}

	fromSyswow := filepath.Join(cfh.Prefixes, "syswow")
	testutil.MakePrefix(t, fromSyswow)
	if err := os.MkdirAll(filepath.Join(fromSyswow, "drive_c/windows/syswow64"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(fromSyswow, "system.reg"), "WINE REGISTRY Version 2\n")
	if got := DetectWineArch(fromSyswow); got != "win64" {
		t.Errorf("arch from syswow64 = %q, want win64", got)
	}

	plain := filepath.Join(cfh.Prefixes, "plain")
	testutil.MakePrefix(t, plain)
	testutil.WriteFile(t, filepath.Join(plain, "system.reg"), "WINE REGISTRY Version 2\n")
	if got := DetectWineArch(plain); got != "win32" {
		t.Errorf("arch with no hints = %q, want win32", got)
	}
}

func TestGetDefaultWineRuntime(t *testing.T) {
	cfh := mustPool(t)
	if got := GetDefaultWineRuntime(cfh.System); got != "" {
		t.Errorf("empty System returned %q", got)
	}

	for _, name := range []string{"10.15", "11.18-staging-wow64", "9.0"} {
		if err := os.MkdirAll(filepath.Join(cfh.System, "Wine", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// sorted order wins, not creation order: "9.0" sorts last
	if got, want := GetDefaultWineRuntime(cfh.System), "System/Wine/9.0"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// mustPool builds a throwaway pool and its layout handle.
func mustPool(t *testing.T) CellarFH {
	t.Helper()
	cfh, err := NewCellarFH(testutil.NewPool(t))
	if err != nil {
		t.Fatalf("NewCellarFH: %v", err)
	}
	return cfh
}

// A core with no provenance is not a reference: unknown origin is not fresh.
func TestCoreTrustedRequiresProvenance(t *testing.T) {
	cfh := mustPool(t)
	if CoreTrusted(cfh, "p") {
		t.Fatal("a prefix with no core at all reported a trusted core")
	}

	hive := cfh.CoreHive("p", "system")
	testutil.WriteFile(t, hive, "WINE REGISTRY Version 2\n")
	if CoreTrusted(cfh, "p") {
		t.Fatal("a core without core.toml was trusted")
	}

	if err := SaveCoreMeta(cfh, "p", CoreMeta{Fresh: false, Arch: "win64"}); err != nil {
		t.Fatal(err)
	}
	if CoreTrusted(cfh, "p") {
		t.Fatal("a core marked not-fresh was trusted")
	}

	if err := SaveCoreMeta(cfh, "p", CoreMeta{Fresh: true, Runner: "System/Wine/x", Arch: "win64"}); err != nil {
		t.Fatal(err)
	}
	if !CoreTrusted(cfh, "p") {
		t.Fatal("a fresh core with provenance was not trusted")
	}

	// and it round-trips as data, with unknown keys rejected
	meta, err := LoadCoreMeta(cfh, "p")
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Fresh || meta.Runner != "System/Wine/x" {
		t.Errorf("core.toml round-trip = %+v", meta)
	}
	testutil.WriteFile(t, CoreMetaPath(cfh, "p"), "fresh = true\nnonsense = 1\n")
	if _, err := LoadCoreMeta(cfh, "p"); err == nil {
		t.Error("an unknown key in core.toml was accepted")
	}
}

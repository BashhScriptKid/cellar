package internal

import (
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal/testutil"
)

func TestNameFromArg(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	if got, err := NameFromArg("plain"); err != nil || got != "plain" {
		t.Errorf("plain name: got (%q,%v)", got, err)
	}

	got, err := NameFromArg(prefix)
	if err != nil {
		t.Fatalf("path: %v", err)
	}
	if got != "demo" {
		t.Errorf("path name = %q, want demo", got)
	}

	// CHARACTERISATION: a path need not exist - the name is derived from the
	// string, and existence is checked later by IsWinePrefix. Recorded so a
	// change of behaviour is deliberate.
	got, err = NameFromArg(filepath.Join(t.TempDir(), "missing"))
	if err != nil {
		t.Errorf("missing path: %v", err)
	}
	if got != "missing" {
		t.Errorf("missing path name = %q, want the basename", got)
	}
}

func TestRequireCmd(t *testing.T) {
	// sh exists on any system that can run these tests
	if err := RequireCmd("sh"); err != nil {
		t.Errorf("RequireCmd(sh): %v", err)
	}
	err := RequireCmd("cellar-definitely-not-a-real-command")
	if err == nil {
		t.Fatal("a missing command was accepted")
	}
	if !strings.Contains(err.Error(), "cellar-definitely-not-a-real-command") {
		t.Errorf("error does not name the command: %v", err)
	}
}

func TestCopyFileOverwrite(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src")
	testutil.WriteFile(t, src, "new")
	dst := filepath.Join(base, "dst")
	testutil.WriteFile(t, dst, "old")

	if err := CopyFileOverwrite(src, dst, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if got := testutil.ReadFile(t, dst); got != "old" {
		t.Errorf("dry run overwrote the destination: %q", got)
	}

	if err := CopyFileOverwrite(src, dst, false); err != nil {
		t.Fatalf("copyFileOverwrite: %v", err)
	}
	if got := testutil.ReadFile(t, dst); got != "new" {
		t.Errorf("overwrite produced %q", got)
	}

	if err := CopyFileOverwrite(filepath.Join(base, "missing"), dst, false); err == nil {
		t.Error("copying a missing source returned no error")
	}
}

// A rebuild drops whatever is not in the pool, so drift has to see profile
// directories, cache directories and unclaimed drive_c paths — not only AppData.
func TestDriftNamesProfileCacheAndAnomalies(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	testutil.MakePrefix(t, prefix)
	testutil.WriteFile(t, filepath.Join(prefix, ".compose.toml"), "manifest = \"x\"\n")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/Documents/keep.txt"), "k")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/Installer/cache.msi"), "msi")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/rogue.ini"), "[x]")

	m := NewManifest(cfh, "pet", "System/Wine/x")
	m.WineUser = "alice"
	report := InspectDrift(cfh, m, prefix)

	if len(report.UnexternalizedProfile) != 1 || report.UnexternalizedProfile[0] != "alice/Documents" {
		t.Errorf("profile = %v, want alice/Documents", report.UnexternalizedProfile)
	}
	if len(report.UnexternalizedCache) != 1 || report.UnexternalizedCache[0] != "windows/Installer" {
		t.Errorf("cache = %v, want windows/Installer", report.UnexternalizedCache)
	}
	if len(report.Anomalies) != 1 || report.Anomalies[0] != "rogue.ini" {
		t.Errorf("anomalies = %v, want rogue.ini", report.Anomalies)
	}
	if !report.IsPet() {
		t.Error("a prefix with unexternalized state reported as not a pet")
	}
	joined := strings.Join(report.Reasons(), "\n")
	for _, want := range []string{"profile directories", "cache directories", "unclaimed drive_c paths"} {
		if !strings.Contains(joined, want) {
			t.Errorf("reasons do not mention %q:\n%s", want, joined)
		}
	}
}

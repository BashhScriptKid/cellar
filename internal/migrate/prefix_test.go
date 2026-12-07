package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
)

// --- fixtures ---------------------------------------------------------------

// --- dosdevices -------------------------------------------------------------

func TestFixDosdevicesRewritesOnlyInternalLinks(t *testing.T) {
	cfh := mustPool(t)

	src := filepath.Join(t.TempDir(), "legacy")
	testutil.MakePrefix(t, src)
	dest := filepath.Join(cfh.Prefixes, "legacy")
	testutil.MakePrefix(t, dest)

	dosDir := filepath.Join(dest, "dosdevices")

	// absolute link straight at the old drive_c: must become relative
	testutil.SymlinkOrSkip(t, filepath.Join(src, "drive_c"), filepath.Join(dosDir, "c:"))
	// absolute link to something else inside the old prefix: rebased onto dest
	testutil.SymlinkOrSkip(t, filepath.Join(src, "drive_c/windows"), filepath.Join(dosDir, "d:"))
	// link to a host path outside the prefix: untouched
	testutil.SymlinkOrSkip(t, "/mnt", filepath.Join(dosDir, "z:"))

	if err := fixDosdevices(src, dest, false); err != nil {
		t.Fatalf("fixDosdevices: %v", err)
	}

	if got, _ := os.Readlink(filepath.Join(dosDir, "c:")); got != "../drive_c" {
		t.Errorf("c: -> %q, want ../drive_c", got)
	}
	if got, _ := os.Readlink(filepath.Join(dosDir, "d:")); got != filepath.Join(dest, "drive_c/windows") {
		t.Errorf("d: -> %q, want it rebased onto the destination", got)
	}
	if got, _ := os.Readlink(filepath.Join(dosDir, "z:")); got != "/mnt" {
		t.Errorf("z: -> %q, a host link must not be touched", got)
	}
}

func TestFixDosdevicesDryRunChangesNothing(t *testing.T) {
	cfh := mustPool(t)
	src := filepath.Join(t.TempDir(), "legacy")
	testutil.MakePrefix(t, src)
	dest := filepath.Join(cfh.Prefixes, "legacy")
	testutil.MakePrefix(t, dest)

	link := filepath.Join(dest, "dosdevices/c:")
	testutil.SymlinkOrSkip(t, filepath.Join(src, "drive_c"), link)

	if err := fixDosdevices(src, dest, true); err != nil {
		t.Fatalf("fixDosdevices dry run: %v", err)
	}
	if got, _ := os.Readlink(link); got != filepath.Join(src, "drive_c") {
		t.Errorf("dry run rewrote the link to %q", got)
	}
}

// --- app links --------------------------------------------------------------

func TestFixAppLinksRepairsProgramFilesAndDriveC(t *testing.T) {
	// Regression: an earlier version only scanned drive_c/* and missed
	// "Program Files/*", which is exactly where compose puts app links.
	cfh := mustPool(t)
	dest := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, dest)

	for _, name := range []string{"Editor", "Loose"} {
		if err := os.MkdirAll(filepath.Join(cfh.Applications, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pfLink := filepath.Join(dest, "drive_c/Program Files/Editor")
	testutil.SymlinkOrSkip(t, "/old/place/Applications/Editor", pfLink)
	looseLink := filepath.Join(dest, "drive_c/Loose")
	testutil.SymlinkOrSkip(t, "/old/place/Applications/Loose", looseLink)

	// a dangling link with no matching app must be left alone
	orphan := filepath.Join(dest, "drive_c/Program Files/Orphan")
	testutil.SymlinkOrSkip(t, "/nowhere/Orphan", orphan)

	// a healthy link must not be rewritten
	healthyTarget := filepath.Join(cfh.Applications, "Editor")
	healthy := filepath.Join(dest, "drive_c/HealthyEditor")
	testutil.SymlinkOrSkip(t, healthyTarget, healthy)

	if err := fixAppLinks(cfh, dest, false); err != nil {
		t.Fatalf("fixAppLinks: %v", err)
	}

	if got, _ := os.Readlink(pfLink); got != filepath.Join(cfh.Applications, "Editor") {
		t.Errorf("Program Files link -> %q, want the pool's Applications/Editor", got)
	}
	if got, _ := os.Readlink(looseLink); got != filepath.Join(cfh.Applications, "Loose") {
		t.Errorf("drive_c link -> %q", got)
	}
	if got, _ := os.Readlink(orphan); got != "/nowhere/Orphan" {
		t.Errorf("orphan link was changed to %q", got)
	}
	if got, _ := os.Readlink(healthy); got != healthyTarget {
		t.Errorf("healthy link was rewritten to %q", got)
	}
}

func TestReplaceSymlinkDoesNotFollow(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	testutil.SymlinkOrSkip(t, target, link)

	newTarget := filepath.Join(dir, "newtarget")
	if err := os.MkdirAll(newTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := internal.ReplaceSymlink(newTarget, link); err != nil {
		t.Fatalf("replaceSymlink: %v", err)
	}
	if got, _ := os.Readlink(link); got != newTarget {
		t.Errorf("link -> %q, want %q", got, newTarget)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("replacing the symlink removed the old target: %v", err)
	}
}

// --- Prefix -----------------------------------------------------------------

func TestPrefixModes(t *testing.T) {
	cases := []struct {
		mode    string
		checkFn func(path string) error
	}{
		{"keep", mustBeRealDir},
		{"link", mustBeSymlink},
		{"delete", mustNotExist},
	}

	for _, c := range cases {
		t.Run(c.mode, func(t *testing.T) {
			cfh := mustPool(t)
			src := filepath.Join(t.TempDir(), "legacy")
			testutil.MakePrefix(t, src)
			testutil.WriteFile(t, filepath.Join(src, "drive_c/marker.txt"), "data")

			dest := filepath.Join(cfh.Prefixes, "moved")
			if err := Prefix(cfh, src, "moved", c.mode, false); err != nil {
				t.Fatalf("Prefix(%s): %v", c.mode, err)
			}

			if !internal.IsWinePrefix(dest) {
				t.Fatal("destination is not a prefix")
			}
			if got := testutil.ReadFile(t, filepath.Join(dest, "drive_c/marker.txt")); got != "data" {
				t.Fatalf("payload not copied: %q", got)
			}
			if err := c.checkFn(src); err != nil {
				t.Errorf("source in mode %s: %v", c.mode, err)
			}
		})
	}
}

func TestPrefixRejectsBadInput(t *testing.T) {
	cfh := mustPool(t)
	good := filepath.Join(t.TempDir(), "legacy")
	testutil.MakePrefix(t, good)

	if err := Prefix(cfh, good, "x", "sideways", false); err == nil {
		t.Error("invalid mode accepted")
	}
	if err := Prefix(cfh, good, "../escape", "keep", false); err == nil {
		t.Error("path traversal in the destination name accepted")
	}
	if err := Prefix(cfh, good, "", "keep", false); err == nil {
		t.Error("empty destination name accepted")
	}
	if err := Prefix(cfh, t.TempDir(), "x", "keep", false); err == nil {
		t.Error("a non-prefix source was accepted")
	}

	occupied := filepath.Join(cfh.Prefixes, "occupied")
	testutil.WriteFile(t, filepath.Join(occupied, "f"), "x")
	if err := Prefix(cfh, good, "occupied", "keep", false); err == nil {
		t.Error("non-empty destination accepted")
	}
}

func TestPrefixDryRunWritesNothing(t *testing.T) {
	cfh := mustPool(t)
	src := filepath.Join(t.TempDir(), "legacy")
	testutil.MakePrefix(t, src)
	dest := filepath.Join(cfh.Prefixes, "moved")

	if err := Prefix(cfh, src, "moved", "link", true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("dry run created the destination")
	}
	if err := mustBeRealDir(src); err != nil {
		t.Error("dry run touched the source")
	}
}

// --- helpers ----------------------------------------------------------------

func mustBeRealDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errNotADir
	}
	return nil
}

func mustBeSymlink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return errNotASymlink
	}
	return nil
}

func mustNotExist(path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	return errShouldBeGone
}

var (
	errNotADir      = os.ErrInvalid
	errNotASymlink  = os.ErrInvalid
	errShouldBeGone = os.ErrInvalid
)

func TestPrefixRequiresRsync(t *testing.T) {
	cfh := mustPool(t)
	src := filepath.Join(t.TempDir(), "legacy")
	testutil.MakePrefix(t, src)

	t.Setenv("PATH", "") // no rsync on PATH

	err := Prefix(cfh, src, "moved", "keep", false)
	if err == nil {
		t.Fatal("a missing rsync was not reported")
	}
	if !strings.Contains(err.Error(), "rsync") {
		t.Fatalf("error does not mention rsync: %v", err)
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

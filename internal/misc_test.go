package internal

import (
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal/testutil"
)

func TestNameFromArg(t *testing.T) {
	cfh := NewCellarFH(testutil.NewPool(t))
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

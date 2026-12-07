package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
)

// captureStderr keeps absorbHiveInProcess's progress output out of the test log.
// hive writes a minimal Wine .reg file describing one key with the given values.
func fragText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func TestAbsorbHiveInProcessIsAdditive(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.reg")
	cur1 := filepath.Join(dir, "cur1.reg")
	cur2 := filepath.Join(dir, "cur2.reg")
	frag := filepath.Join(dir, "out", "System.reg")

	testutil.Hive(t, base, `Software\DemoApp`, map[string]string{"Preset": "dword:00000001"})
	// session 1 adds Licence
	testutil.Hive(t, cur1, `Software\DemoApp`, map[string]string{
		"Preset":  "dword:00000001",
		"Licence": `"ABC-123"`,
	})
	// session 2's hive holds only its own write
	testutil.Hive(t, cur2, `Software\DemoApp`, map[string]string{
		"Preset": "dword:00000001",
		"Patch":  `"v2"`,
	})

	// absorb prints a one-line summary; keep it out of the test log
	_ = testutil.CaptureStderr(t, func() {
		if err := absorbHiveInProcess(base, cur1, frag); err != nil {
			t.Errorf("first absorb: %v", err)
			return
		}
		if err := absorbHiveInProcess(base, cur2, frag); err != nil {
			t.Errorf("second absorb: %v", err)
		}
	})

	got := fragText(t, frag)
	if got == "" {
		t.Fatal("no fragment was written")
	}
	for _, want := range []string{"Licence", "Patch"} {
		if !strings.Contains(got, want) {
			t.Errorf("fragment lost %q after the second session:\n%s", want, got)
		}
	}
	// the baseline value must not be recorded as app state
	if strings.Contains(got, "Preset") {
		t.Errorf("fragment recorded a value that predates the baseline:\n%s", got)
	}
}

func TestAbsorbHiveInProcessCreatesParentDir(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.reg")
	cur := filepath.Join(dir, "cur.reg")
	frag := filepath.Join(dir, "deep", "nested", "User.reg")

	testutil.Hive(t, base, `Software\App`, map[string]string{"v": "dword:00000001"})
	testutil.Hive(t, cur, `Software\App`, map[string]string{"v": "dword:00000002"})

	if err := absorbHiveInProcess(base, cur, frag); err != nil {
		t.Fatalf("absorb: %v", err)
	}
	if _, err := os.Stat(frag); err != nil {
		t.Fatalf("fragment not created in a new directory: %v", err)
	}
}

func TestAbsorbHiveInProcessIgnoresNoise(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.reg")
	cur := filepath.Join(dir, "cur.reg")
	frag := filepath.Join(dir, "frag.reg")

	testutil.Hive(t, base, `Software\Wine`, map[string]string{"a": "dword:00000001"})
	testutil.Hive(t, cur, `Software\Wine`, map[string]string{"a": "dword:00000002"})

	if err := absorbHiveInProcess(base, cur, frag); err != nil {
		t.Fatalf("absorb: %v", err)
	}
	if got := fragText(t, frag); got != "" {
		t.Errorf("a fragment was written for an ignored subtree:\n%s", got)
	}
}

func TestAbsorbHiveInProcessMissingInputsAreNoOps(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "present.reg")
	testutil.Hive(t, present, `Software\App`, map[string]string{"v": "dword:00000001"})

	cases := []struct{ name, base, cur string }{
		{"no baseline", filepath.Join(dir, "nope.reg"), present},
		{"no current hive", present, filepath.Join(dir, "nope.reg")},
	}
	for _, c := range cases {
		frag := filepath.Join(dir, c.name+".reg")
		if err := absorbHiveInProcess(c.base, c.cur, frag); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if _, err := os.Stat(frag); !os.IsNotExist(err) {
			t.Errorf("%s: a fragment was written anyway", c.name)
		}
	}
}

func TestAbsorbHiveInProcessInheritsArch(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.reg")
	cur := filepath.Join(dir, "cur.reg")
	frag := filepath.Join(dir, "frag.reg")

	// baseline carries the arch, the session hive has none of its own
	if err := os.WriteFile(base, []byte("WINE REGISTRY Version 2\n#arch=win32\n\n[Software\\App] 1\n\"v\"=dword:00000001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cur, []byte("WINE REGISTRY Version 2\n\n[Software\\App] 1\n\"v\"=dword:00000002\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := absorbHiveInProcess(base, cur, frag); err != nil {
		t.Fatalf("absorb: %v", err)
	}
	if got := fragText(t, frag); !strings.Contains(got, "#arch=win32") {
		t.Errorf("fragment did not inherit the arch:\n%s", got)
	}
}

func TestMountSessionRejectsShortArgumentList(t *testing.T) {
	// the hidden subcommand is spawned by runOverlayNamespace; a truncated
	// argument list must fail loudly rather than mounting something wrong
	err := MountSession([]string{"sess", "prefix"})
	if err == nil {
		t.Fatal("a short argument list was accepted")
	}
	if !strings.Contains(err.Error(), "__mount-session") {
		t.Errorf("error does not name the subcommand: %v", err)
	}
}

func TestValidMountSize(t *testing.T) {
	good := []string{"256M", "1G", "512k", "64m", "4096"}
	for _, s := range good {
		if !internal.ValidMountSize(s) {
			t.Errorf("%q should be accepted", s)
		}
	}
	bad := []string{"", "M", "256M,suid", "1 G", "-1G", "abc", "256MB", "1T"}
	for _, s := range bad {
		if internal.ValidMountSize(s) {
			t.Errorf("%q should be rejected", s)
		}
	}
}

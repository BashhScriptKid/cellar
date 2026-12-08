package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"
	"Cellar/internal/testutil"
)

// drySession runs a dry session against the prefix, discarding or not.
func drySession(cfh internal.CellarFH, name string, discard bool) error {
	return Run(cfh, Options{
		Name:    name,
		App:     `Z:\tools\ntobjprobe64.exe`,
		DryRun:  true,
		Discard: discard,
	})
}

func discardPool(t *testing.T) internal.CellarFH {
	t.Helper()
	cfh, err := internal.NewCellarFH(t.TempDir())
	if err != nil {
		t.Fatalf("NewCellarFH: %v", err)
	}
	for _, dir := range []string{cfh.Prefixes, cfh.Manifests, cfh.SupportApplicationsRegistries} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return cfh
}

// A discarding session is a tool, not an app: it needs no core hive, because there
// is no baseline to diff a fold against when nothing is folded.
func TestDiscardSessionNeedsNoCore(t *testing.T) {
	cfh := discardPool(t)
	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)
	testutil.MakeRunner(t, cfh.Root, "11.18")
	m := internal.NewManifest(cfh, "p", "System/Wine/11.18")
	if err := m.Save(filepath.Join(cfh.Manifests, "p.toml")); err != nil {
		t.Fatal(err)
	}
	// No Support/Prefixes/Core/p/*.reg here.

	// A normal session copies the core hives in as its baseline before running and
	// would fail on the missing file; a tool has no baseline to copy.
	out := testutil.CaptureStdout(t, func() {
		if err := drySession(cfh, "p", true); err != nil {
			t.Fatalf("discard session: %v", err)
		}
	})
	if !strings.Contains(out, "bwrap") {
		t.Errorf("dry run printed no bwrap plan:\n%s", out)
	}
	if entries, err := os.ReadDir(cfh.SupportApplicationsRegistries); err == nil && len(entries) != 0 {
		t.Errorf("a discarding session left fragments: %v", entries)
	}
}

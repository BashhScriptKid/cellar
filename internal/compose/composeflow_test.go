package compose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
	"time"
)

// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
// poolSnapshot fingerprints every file under the pool: name, mode and content.
func TestComposeDryRunChangesNothingButPlans(t *testing.T) {
	cfh := mustPool(t)

	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	m.Apps = []internal.ManifestApp{{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfh.Applications, "Editor"), 0o755); err != nil {
		t.Fatal(err)
	}

	before := testutil.PoolSnapshot(t, cfh.Root)

	var err error
	output := testutil.CaptureStderr(t, func() {
		err = Run(cfh, Options{Name: "demo", DryRun: true})
	})
	if err != nil {
		t.Fatalf("Compose dry run: %v\n%s", err, output)
	}

	if diffs := testutil.DiffSnapshots(before, testutil.PoolSnapshot(t, cfh.Root)); len(diffs) != 0 {
		t.Fatalf("a dry run modified the pool:\n  %s", strings.Join(diffs, "\n  "))
	}

	// a dry run that prints nothing would be useless, so assert it produced a plan
	for _, want := range []string{"compose: prefix=", "wineboot", "compose: done"} {
		if !strings.Contains(output, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, output)
		}
	}
}

// makeRunner writes stub wine binaries so the non-dry code path passes its
// executable check. Nothing here is ever run: the prefix already exists.
func TestComposeOnExistingPrefixIsANoop(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)
	testutil.MakeRunner(t, cfh.Root, "11.18")

	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	before := testutil.PoolSnapshot(t, cfh.Root)
	var err error
	output := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{Name: "demo"}) })
	if err != nil {
		t.Fatalf("Compose: %v\n%s", err, output)
	}
	if !strings.Contains(output, "already composed") {
		t.Errorf("expected the already-composed message:\n%s", output)
	}
	if diffs := testutil.DiffSnapshots(before, testutil.PoolSnapshot(t, cfh.Root)); len(diffs) != 0 {
		t.Fatalf("re-composing an existing prefix changed it:\n  %s", strings.Join(diffs, "\n  "))
	}
}

func TestComposeValidation(t *testing.T) {
	cfh := mustPool(t)

	if err := Run(cfh, Options{}); err == nil {
		t.Error("empty name accepted")
	}
	if err := Run(cfh, Options{Name: "missing"}); err == nil {
		t.Error("missing manifest accepted")
	}

	// a manifest without a runner cannot be composed
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "norunner.toml"), "prefix = \"norunner\"\n")
	err := Run(cfh, Options{Name: "norunner", DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "runner is required") {
		t.Errorf("got %v, want a runner-required error", err)
	}

	// a real (non-dry) compose refuses to run without a usable runner
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "badrunner.toml"), "runner = \"System/Wine/nope\"\n")
	err = Run(cfh, Options{Name: "badrunner"})
	if err == nil || !strings.Contains(err.Error(), "wine/wineboot missing") {
		t.Errorf("got %v, want a missing-runner error", err)
	}
}

func TestComposeRebuildDryRunPlansRemoval(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	// A rebuild is only planned when the prefix is fully described: compose
	// stamp, baselines, and a fragment for every declared app. Anything less is
	// state nobody can restore, and --rebuild refuses it (see the pet tests).
	testutil.WriteFile(t, filepath.Join(prefix, ".compose.lock"), "composed\n")
	for _, h := range []struct{ name, file string }{
		{"system", filepath.Join(prefix, "system.reg")},
		{"user", filepath.Join(prefix, "user.reg")},
	} {
		testutil.WriteFile(t, filepath.Join(cfh.CoreDir("demo"), h.name+".reg"), testutil.ReadFile(t, h.file))
	}

	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	m.Apps = []internal.ManifestApp{{Name: "Demo", Path: "Applications/Demo", Exe: "demo.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfh.Applications, "Demo", "demo.exe"), "MZ")
	testutil.Hive(t, filepath.Join(cfh.RegistryDir("Demo"), "User.reg"),
		`Software\Demo`, map[string]string{"v": `"1"`})
	if err := internal.SaveCoreMeta(cfh, "demo", internal.CoreMeta{
		Fresh: true, Runner: "System/Wine/11.18", Arch: "win64", Created: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	before := testutil.PoolSnapshot(t, cfh.Root)
	var err error
	output := testutil.CaptureStderr(t, func() {
		err = Run(cfh, Options{Name: "demo", DryRun: true, Rebuild: true})
	})
	if err != nil {
		t.Fatalf("rebuild dry run: %v\n%s", err, output)
	}
	if !strings.Contains(output, "rm -rf "+prefix) {
		t.Errorf("rebuild dry run did not plan the removal:\n%s", output)
	}
	if diffs := testutil.DiffSnapshots(before, testutil.PoolSnapshot(t, cfh.Root)); len(diffs) != 0 {
		t.Fatalf("rebuild dry run modified the pool:\n  %s", strings.Join(diffs, "\n  "))
	}
}

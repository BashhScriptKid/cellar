package verify

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
	"time"
)

// userCurrent mirrors what verify does when $USER is unset.
// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
// newPool builds a throwaway pool and isolates $HOME: verifyPoolInvariants
// inspects ~/.wine and the wine guard, which must not depend on the host.
// healthyPool builds a pool where every check passes.
func healthyPool(t *testing.T) internal.CellarFH {
	t.Helper()
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18")

	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))
	if err := os.MkdirAll(filepath.Join(cfh.Applications, "Editor"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfh.Applications, "Editor", "editor.exe"), "MZ")

	m := internal.NewManifest(cfh, "demo", runner)
	m.Apps = []internal.ManifestApp{{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	// A healthy pool is also one where a rebuild loses nothing: the prefix
	// carries its compose stamp and a baseline, and every declared app has a
	// fragment that matches the live hive (the drift check reports otherwise).
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.WriteFile(t, filepath.Join(prefix, ".compose.lock"), "composed\n")
	for _, h := range []struct{ name, file string }{
		{"system", filepath.Join(prefix, "system.reg")},
		{"user", filepath.Join(prefix, "user.reg")},
	} {
		testutil.Hive(t, h.file, `Software\Editor`, map[string]string{"v": `"1"`})
		testutil.WriteFile(t, filepath.Join(cfh.CoreDir("demo"), h.name+".reg"), testutil.ReadFile(t, h.file))
	}
	trustedCore(t, cfh, "demo")
	testutil.Hive(t, filepath.Join(cfh.RegistryDir("Editor"), "User.reg"),
		`Software\Editor`, map[string]string{"v": `"1"`})
	return cfh
}

// trustedCore gives a fixture core the provenance drift requires.
func trustedCore(t *testing.T, cfh internal.CellarFH, prefix string) {
	t.Helper()
	if err := internal.SaveCoreMeta(cfh, prefix, internal.CoreMeta{
		Fresh: true, Runner: "System/Wine/11.18", Arch: "win64", Created: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRunOnHealthyPool(t *testing.T) {
	cfh := healthyPool(t)

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err != nil {
		t.Fatalf("verify on a healthy pool failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "warnings=0 failures=0") {
		t.Errorf("unexpected summary:\n%s", out)
	}
	if strings.Contains(out, "FAIL") {
		t.Errorf("unexpected failure:\n%s", out)
	}
}

func TestRunReportsBrokenPrefix(t *testing.T) {
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18")

	// a prefix directory with no hives at all
	if err := os.MkdirAll(filepath.Join(cfh.Prefixes, "broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := internal.NewManifest(cfh, "broken", runner)
	if err := m.Save(filepath.Join(cfh.Manifests, "broken.toml")); err != nil {
		t.Fatal(err)
	}

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err == nil {
		t.Fatalf("a broken prefix was reported as healthy:\n%s", out)
	}
	if !strings.Contains(out, "missing system.reg") || !strings.Contains(out, "missing drive_c") {
		t.Errorf("missing-registry failures not reported:\n%s", out)
	}
}

func TestRunFailsOnMissingAppSource(t *testing.T) {
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18")
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))

	m := internal.NewManifest(cfh, "demo", runner)
	m.Apps = []internal.ManifestApp{{Name: "Ghost", Path: "Applications/Ghost", Exe: "ghost.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err == nil {
		t.Fatalf("a missing app source did not fail:\n%s", out)
	}
	if !strings.Contains(out, "app source missing: Applications/Ghost") {
		t.Errorf("app failure not named:\n%s", out)
	}
}

func TestRunFailsOnMissingRunner(t *testing.T) {
	cfh := mustPool(t)
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))
	m := internal.NewManifest(cfh, "demo", "System/Wine/does-not-exist")
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err == nil {
		t.Fatalf("a missing runner did not fail:\n%s", out)
	}
	if !strings.Contains(out, "wine not executable") {
		t.Errorf("runner failure not reported:\n%s", out)
	}
}

func TestRunWarnsAndStrictEscalates(t *testing.T) {
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18")
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))

	// manifest without a prefix name: a warning, not a failure
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "demo.toml"), "runner = \""+runner+"\"\n")

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err != nil {
		t.Fatalf("a warning-only pool failed without --strict: %v\n%s", err, out)
	}
	if !strings.Contains(out, "WARN demo: PREFIX unset") {
		t.Errorf("expected a PREFIX warning:\n%s", out)
	}

	out = testutil.CaptureStderr(t, func() { err = Run(cfh, Options{Strict: true}) })
	if err == nil {
		t.Fatalf("--strict did not escalate the warning:\n%s", out)
	}
	if !strings.Contains(err.Error(), "warning") {
		t.Errorf("unexpected strict error: %v", err)
	}
}

func TestRunFailsWhenUserDirIsASymlink(t *testing.T) {
	cfh := mustPool(t)

	// replace the real User dir with a symlink: run cannot mount on one
	if err := os.RemoveAll(cfh.User); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, cfh.User); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err == nil {
		t.Fatalf("a symlinked User dir did not fail:\n%s", out)
	}
	if !strings.Contains(out, "is a symlink") {
		t.Errorf("symlink failure not reported:\n%s", out)
	}
}

func TestRunWarnsOnMissingPoolDirs(t *testing.T) {
	cfh := mustPool(t)
	if err := os.RemoveAll(cfh.SupportApplications); err != nil {
		t.Fatal(err)
	}

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err != nil {
		t.Fatalf("a missing pool dir should warn, not fail: %v\n%s", err, out)
	}
	if !strings.Contains(out, "missing pool dir") {
		t.Errorf("missing pool dir not warned:\n%s", out)
	}
}

func TestRunChecksNamedPrefixesOnly(t *testing.T) {
	cfh := healthyPool(t)

	// a second, broken prefix that must be ignored when a name is given
	if err := os.MkdirAll(filepath.Join(cfh.Prefixes, "broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "broken.toml"), "runner = \"System/Wine/11.18\"\n")

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{Names: []string{"demo"}}) })
	if err != nil {
		t.Fatalf("checking one healthy prefix failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "broken") {
		t.Errorf("an unrequested prefix was checked:\n%s", out)
	}
}

func TestRunDeepFindsDanglingSymlinks(t *testing.T) {
	cfh := healthyPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")

	// a link whose target does not exist, somewhere a shallow check never looks
	dangling := filepath.Join(prefix, "drive_c/windows/system32/ghost.dll")
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone.dll"), dangling); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{Names: []string{"demo"}}) })
	if err != nil {
		t.Fatalf("shallow verify should not fail on a dangling link: %v\n%s", err, out)
	}
	if strings.Contains(out, "dangling symlink") {
		t.Errorf("shallow verify reported a dangling link:\n%s", out)
	}

	out = testutil.CaptureStderr(t, func() { err = Run(cfh, Options{Names: []string{"demo"}, Deep: true}) })
	if !strings.Contains(out, "dangling symlink") {
		t.Errorf("--deep did not report the dangling link:\n%s", out)
	}
	// and it stays a warning, not a failure
	if err != nil {
		t.Errorf("--deep turned a warning into a failure: %v", err)
	}
}

func TestRunReportsWineUserDirForManifestUser(t *testing.T) {
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18")
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	// the manifest names a different Wine user than the filesystem provides
	m := internal.NewManifest(cfh, "demo", runner)
	m.WineUser = "someoneelse"
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	var err error
	out := testutil.CaptureStderr(t, func() { err = Run(cfh, Options{}) })
	if err != nil {
		t.Fatalf("a missing user profile should warn, not fail: %v\n%s", err, out)
	}
	if !strings.Contains(out, "user dir missing") || !strings.Contains(out, "someoneelse") {
		t.Errorf("missing Wine user dir not reported for the manifest user:\n%s", out)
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

// composeDriftFixture builds a composed-looking prefix: manifest, prefix with
// both hives, the .compose.lock stamp, and a baseline snapshot.
func composeDriftFixture(t *testing.T, liveKeys map[string]map[string]string) (internal.CellarFH, internal.Manifest) {
	t.Helper()
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18-test")

	m := internal.NewManifest(cfh, "pet", runner)
	m.Apps = []internal.ManifestApp{{Name: "PetApp", Path: "Applications/PetApp", Exe: "pet.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "pet.toml")); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfh.Applications, "PetApp", "pet.exe"), "")

	prefix := filepath.Join(cfh.Prefixes, "pet")
	testutil.MakePrefix(t, prefix)
	testutil.WriteFile(t, filepath.Join(prefix, ".compose.lock"), "composed\n")

	// baseline = what compose produced
	for _, h := range []struct{ name, file string }{
		{"system", filepath.Join(prefix, "system.reg")},
		{"user", filepath.Join(prefix, "user.reg")},
	} {
		testutil.Hive(t, h.file, `Software\Baseline`, map[string]string{"v": `"1"`})
		testutil.WriteFile(t, filepath.Join(cfh.CoreDir("pet"), h.name+".reg"), testutil.ReadFile(t, h.file))
	}
	trustedCore(t, cfh, "pet")

	// the live hives then drift beyond the baseline
	for key, values := range liveKeys {
		testutil.Hive(t, filepath.Join(prefix, "user.reg"), key, values)
	}
	return cfh, m
}

func TestVerifyWarnsAboutStateWrittenOutsideASession(t *testing.T) {
	cfh, _ := composeDriftFixture(t, map[string]map[string]string{
		`Software\InstalledByHand`: {"licence": `"yes"`},
	})

	out := testutil.CaptureStderr(t, func() {
		if err := Run(cfh, Options{Names: []string{"pet"}}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})

	if !strings.Contains(out, "written outside a session") {
		t.Errorf("untracked registry state was not reported:\n%s", out)
	}
}

// State that a fragment does describe is not drift: rebuild restores it.
func TestVerifyIsQuietWhenFragmentsCoverTheState(t *testing.T) {
	cfh, _ := composeDriftFixture(t, nil)
	prefix := filepath.Join(cfh.Prefixes, "pet")

	// the app's fragment and the live hive agree
	testutil.Hive(t, filepath.Join(cfh.RegistryDir("PetApp"), "User.reg"),
		`Software\PetApp`, map[string]string{"setting": `"1"`})
	testutil.Hive(t, filepath.Join(prefix, "user.reg"),
		`Software\PetApp`, map[string]string{"setting": `"1"`})

	out := testutil.CaptureStderr(t, func() {
		if err := Run(cfh, Options{Names: []string{"pet"}}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})

	if strings.Contains(out, "written outside a session") {
		t.Errorf("fragment-covered state was reported as drift:\n%s", out)
	}
	if strings.Contains(out, "no registry fragments") {
		t.Errorf("fragments exist but were reported missing:\n%s", out)
	}
}

// A whole-prefix capture describes state, so it is not drift.
func TestPrefixFragmentCountsAsDescribedState(t *testing.T) {
	cfh, _ := composeDriftFixture(t, map[string]map[string]string{
		`Software\InstalledByHand`: {"licence": `"yes"`},
	})

	out := testutil.CaptureStderr(t, func() {
		if err := Run(cfh, Options{Names: []string{"pet"}}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	if !strings.Contains(out, "written outside a session") {
		t.Fatalf("fixture should start as drift:\n%s", out)
	}

	// capture exactly what the prefix holds beyond its core
	testutil.Hive(t, filepath.Join(cfh.SupportPrefixesRegistries, "pet", "User.reg"),
		`Software\InstalledByHand`, map[string]string{"licence": `"yes"`})

	out = testutil.CaptureStderr(t, func() {
		if err := Run(cfh, Options{Names: []string{"pet"}}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	if strings.Contains(out, "written outside a session") {
		t.Errorf("a captured prefix still reports drift:\n%s", out)
	}
	if !strings.Contains(out, "ok") && strings.Contains(out, "WARN") {
		t.Errorf("a captured prefix still warns:\n%s", out)
	}
}

// LocalLow is scanned like the other AppData locations; before this it was
// invisible to verify, which is how a rebuild could drop a game's saves in
// silence.
func TestVerifyReportsUnexternalizedLocalLow(t *testing.T) {
	cfh, _ := composeDriftFixture(t, nil)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	user := internal.DetectWineArch(prefix)
	_ = user
	usersDir := filepath.Join(prefix, "drive_c/users")
	entries, err := os.ReadDir(usersDir)
	if err != nil || len(entries) == 0 {
		t.Skip("fixture has no user dir")
	}
	testutil.WriteFile(t, filepath.Join(usersDir, entries[0].Name(), "AppData/LocalLow/SomeGame/save.dat"), "x")

	out := testutil.CaptureStderr(t, func() {
		if err := Run(cfh, Options{Names: []string{"pet"}}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
	if !strings.Contains(out, "LocalLow/SomeGame") {
		t.Errorf("LocalLow was not reported as unexternalized:\n%s", out)
	}
}

// The winetricks check is a warning-only path that no fixture reached: a verb with
// no cached payload is exactly the silent install failure it exists to catch.
func TestWinetricksRecipeWarnsAboutMissingVerbs(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, filepath.Join(dir, "winetricks.verb"), "corefonts\ndotnet48\n# a comment\n\n")

	var warnings []string
	warn := func(format string, args ...any) {
		warnings = append(warnings, strings.TrimSpace(fmt.Sprintf(format, args...)))
	}

	// No cache directory for either verb yet.
	verifyWinetricksRecipe("Winetricks", "System/Winetricks", dir, "corefonts\ndotnet48\n", warn)
	if len(warnings) != 2 {
		t.Fatalf("warnings = %v, want one per verb", warnings)
	}
	for _, w := range warnings {
		if !strings.Contains(w, "cache missing/empty") {
			t.Errorf("warning does not say what is wrong: %q", w)
		}
	}

	// Give one verb a cached payload: only the other is reported.
	testutil.WriteFile(t, filepath.Join(dir, "corefonts", "arial32.exe"), "MZ")
	warnings = nil
	verifyWinetricksRecipe("Winetricks", "System/Winetricks", dir, "corefonts\ndotnet48\n", warn)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "dotnet48") {
		t.Errorf("warnings = %v, want just dotnet48", warnings)
	}

	// A file with no verbs at all is its own warning.
	warnings = nil
	verifyWinetricksRecipe("Winetricks", "System/Winetricks", dir, "\n# nothing but comments\n", warn)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "empty winetricks.verb") {
		t.Errorf("warnings = %v, want the empty-recipe warning", warnings)
	}
}

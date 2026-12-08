package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
)

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDispatchHelpAndUnknown(t *testing.T) {
	if err := dispatch([]string{"cellar", "help"}); err != nil {
		t.Errorf("help returned an error: %v", err)
	}
	if err := dispatch([]string{"cellar", "--help"}); err != nil {
		t.Errorf("--help returned an error: %v", err)
	}
	if err := dispatch([]string{"cellar", "definitely-not-a-command"}); err == nil {
		t.Error("an unknown subcommand returned no error")
	}
}

func TestDispatchMissingArguments(t *testing.T) {
	// every verb must fail loudly with its usage rather than doing something odd
	for _, cmd := range []string{"compose", "run", "import", "migrate", "migrate-appdata", "registry"} {
		if err := dispatch([]string{"cellar", cmd}); err == nil {
			t.Errorf("%s with no arguments returned no error", cmd)
		}
	}
}

func TestRegistryCanonToStdout(t *testing.T) {
	t.Setenv("WIN_ROOT", t.TempDir())
	in := writeTemp(t, "in.reg", `WINE REGISTRY Version 2
#arch=win64

[Zeta]
"b"=dword:00000002
"a"=dword:00000001

[Alpha]
"k"="v"
`)

	var err error
	out := testutil.CaptureStdout(t, func() { err = dispatch([]string{"cellar", "registry", "canon", in}) })
	if err != nil {
		t.Fatalf("canon: %v", err)
	}
	if !strings.Contains(out, "WINE REGISTRY Version 2") {
		t.Fatalf("canon printed no hive header:\n%s", out)
	}
	if strings.Index(out, "[Alpha]") > strings.Index(out, "[Zeta]") {
		t.Errorf("canon output is not sorted:\n%s", out)
	}
	if strings.Contains(out, "1700") {
		t.Errorf("canon kept a timestamp:\n%s", out)
	}
}

func TestRegistryDiffIdenticalIsEmpty(t *testing.T) {
	t.Setenv("WIN_ROOT", t.TempDir())
	body := `WINE REGISTRY Version 2
#arch=win64

[Software\App] 1700000000
"v"=dword:00000001
`
	a := writeTemp(t, "a.reg", body)
	b := writeTemp(t, "b.reg", body)

	var err error
	out := testutil.CaptureStdout(t, func() {
		err = dispatch([]string{"cellar", "registry", "diff", "--root", "HKLM/Software/App", a, b})
	})
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	for _, want := range []string{"added keys:    0", "removed keys:  0", "value changes: 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff output missing %q:\n%s", want, out)
		}
	}
}

// TestRegistryAbsorbIsAdditiveAcrossSessions is the CLI-level regression for the
// bug that shipped in the shell version: a second session whose hive holds only
// its own write must not wipe the first session's fragment values.
func TestRegistryAbsorbIsAdditiveAcrossSessions(t *testing.T) {
	t.Setenv("WIN_ROOT", t.TempDir())
	dir := t.TempDir()

	base := filepath.Join(dir, "base.reg")
	if err := os.WriteFile(base, []byte("WINE REGISTRY Version 2\n#arch=win64\n\n[Software\\DemoApp] 1700000000\n\"Preset\"=dword:00000001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s1 := filepath.Join(dir, "s1.reg")
	if err := os.WriteFile(s1, []byte("WINE REGISTRY Version 2\n#arch=win64\n\n[Software\\DemoApp] 1700000001\n\"Preset\"=dword:00000001\n\"Licence\"=\"ABC-123\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s2 := filepath.Join(dir, "s2.reg")
	if err := os.WriteFile(s2, []byte("WINE REGISTRY Version 2\n#arch=win64\n\n[Software\\DemoApp] 1700000002\n\"Preset\"=dword:00000001\n\"Patch\"=\"v2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	frag := filepath.Join(dir, "DemoApp.reg")

	for _, current := range []string{s1, s2} {
		var err error
		out := testutil.CaptureStdout(t, func() {
			err = dispatch([]string{"cellar", "registry", "absorb", "--base", base, "--current", current, "--fragment", frag})
		})
		if err != nil {
			t.Fatalf("absorb %s: %v\n%s", filepath.Base(current), err, out)
		}
	}

	absorbed, err := os.ReadFile(frag)
	if err != nil {
		t.Fatalf("fragment not written: %v", err)
	}
	for _, want := range []string{"Licence", "Patch"} {
		if !strings.Contains(string(absorbed), want) {
			t.Errorf("fragment lost %q after the second session:\n%s", want, absorbed)
		}
	}
	if strings.Contains(string(absorbed), "Preset") {
		t.Errorf("fragment recorded a value that predates the baseline:\n%s", absorbed)
	}
}

func TestRegistryAbsorbWritesNothingForNoise(t *testing.T) {
	t.Setenv("WIN_ROOT", t.TempDir())
	dir := t.TempDir()

	base := filepath.Join(dir, "base.reg")
	if err := os.WriteFile(base, []byte("WINE REGISTRY Version 2\n#arch=win64\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// only Wine's own churn: nothing should be written
	current := filepath.Join(dir, "cur.reg")
	noisy := "WINE REGISTRY Version 2\n#arch=win64\n\n[Software\\\\Wine\\\\Fonts] 1\n\"x\"=dword:00000001\n"
	if err := os.WriteFile(current, []byte(noisy), 0o644); err != nil {
		t.Fatal(err)
	}
	frag := filepath.Join(dir, "frag.reg")

	var err error
	out := testutil.CaptureStdout(t, func() {
		err = dispatch([]string{"cellar", "registry", "absorb", "--base", base, "--current", current, "--fragment", frag})
	})
	if err != nil {
		t.Fatalf("absorb: %v\n%s", err, out)
	}
	if !strings.Contains(out, "no registry change") {
		t.Errorf("expected a no-change report, got %q", out)
	}
	if _, err := os.Stat(frag); !os.IsNotExist(err) {
		t.Error("a fragment file was written for ignored noise")
	}
}

func TestMigrateAppDataApplyRequiresSelection(t *testing.T) {
	t.Setenv("WIN_ROOT", t.TempDir())
	err := dispatch([]string{"cellar", "migrate-appdata", "--apply", "whatever"})
	if err == nil || !strings.Contains(err.Error(), "--all or --only") {
		t.Fatalf("got %v, want a --all/--only error", err)
	}
}

func TestComposeUnknownPrefixFails(t *testing.T) {
	t.Setenv("WIN_ROOT", t.TempDir())
	err := dispatch([]string{"cellar", "compose", "-n", "no-such-prefix"})
	if err == nil {
		t.Fatal("compose on an unknown prefix returned no error")
	}
}

func TestRunUnknownPrefixFails(t *testing.T) {
	t.Setenv("WIN_ROOT", t.TempDir())
	err := dispatch([]string{"cellar", "run", "-n", "no-such-prefix"})
	if err == nil {
		t.Fatal("run on an unknown prefix returned no error")
	}
}

// --- status / verify / sync ------------------------------------------------

func addPrefix(t *testing.T, cfh internal.CellarFH, name string) {
	t.Helper()
	prefix := filepath.Join(cfh.Prefixes, name)
	if err := os.MkdirAll(filepath.Join(prefix, "drive_c/windows/system32"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prefix, "system.reg"), []byte("WINE REGISTRY Version 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := internal.NewManifest(cfh, name, "System/Wine/11.18")
	if err := m.Save(filepath.Join(cfh.Manifests, name+".toml")); err != nil {
		t.Fatal(err)
	}
}

func TestStatusCommandOutput(t *testing.T) {
	cfh := mustPool(t)
	addPrefix(t, cfh, "demo")

	var err error
	out := testutil.CaptureStdout(t, func() { err = dispatch([]string{"cellar", "status", "--no-sizes"}) })
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, "PREFIX") {
		t.Fatalf("no table header:\n%s", out)
	}
	if !strings.Contains(out, "demo") {
		t.Fatalf("prefix row missing:\n%s", out)
	}
	if strings.Contains(out, "pool usage") {
		t.Errorf("--no-sizes still printed pool usage:\n%s", out)
	}
}

func TestStatusAppsViewCommand(t *testing.T) {
	cfh := mustPool(t)
	addPrefix(t, cfh, "demo")
	m, err := internal.LoadManifestByArg(cfh, "demo")
	if err != nil {
		t.Fatal(err)
	}
	m.Apps = []internal.ManifestApp{{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	var runErr error
	out := testutil.CaptureStdout(t, func() { runErr = dispatch([]string{"cellar", "status", "--apps"}) })
	if runErr != nil {
		t.Fatalf("status --apps: %v", runErr)
	}
	if !strings.Contains(out, "Editor") || !strings.Contains(out, "demo(apps)") {
		t.Fatalf("apps view missing ownership:\n%s", out)
	}
}

func TestVerifyCommandExitCode(t *testing.T) {
	cfh := mustPool(t)
	addPrefix(t, cfh, "demo")

	var err error
	_ = testutil.CaptureStdout(t, func() { err = dispatch([]string{"cellar", "verify"}) })
	// the prefix has no runner on disk, so this must fail loudly
	if err == nil {
		t.Fatal("verify on a prefix with no runner returned success")
	}

	// a completely empty pool is healthy
	empty := mustPool(t)
	_ = testutil.CaptureStdout(t, func() { err = dispatch([]string{"cellar", "verify"}) })
	if err != nil {
		t.Fatalf("verify on an empty pool failed: %v", err)
	}
	_ = empty
}

func TestSyncCommandIsDryByDefault(t *testing.T) {
	cfh := mustPool(t)
	for _, rel := range []string{"Applications/A/lib/foo.dll", "Applications/B/lib/foo.dll"} {
		path := filepath.Join(cfh.Root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, 8192), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var err error
	_ = testutil.CaptureStdout(t, func() {
		err = dispatch([]string{"cellar", "sync", "--no-refresh-prefixes"})
	})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}

	info, statErr := os.Stat(filepath.Join(cfh.Applications, "A/lib/foo.dll"))
	if statErr != nil {
		t.Fatal(statErr)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat_t")
	}
	if st.Nlink != 1 {
		t.Errorf("sync without --apply linked files (nlink=%d)", st.Nlink)
	}
}

func TestSyncCommandRejectsStrayArgs(t *testing.T) {
	_ = mustPool(t)
	err := dispatch([]string{"cellar", "sync", "unexpected"})
	if err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("got %v, want an unexpected-argument error", err)
	}
}

func TestMountSessionHiddenSubcommand(t *testing.T) {
	// runOverlayNamespace re-execs the binary as `cellar __mount-session ...`;
	// a truncated invocation must fail loudly instead of mounting something.
	_ = mustPool(t)
	err := dispatch([]string{"cellar", "__mount-session", "sess", "prefix"})
	if err == nil {
		t.Fatal("a short __mount-session argument list was accepted")
	}
	if !strings.Contains(err.Error(), "__mount-session") {
		t.Fatalf("error does not name the subcommand: %v", err)
	}
}

func TestUnknownSubcommandIsAnError(t *testing.T) {
	_ = mustPool(t)
	err := dispatch([]string{"cellar", "definitely-not-a-verb"})
	if err == nil {
		t.Fatal("an unknown subcommand returned no error")
	}
}

// runPlan builds a minimal composable pool and returns what `cellar run -n`
// prints for it, so argument handling can be asserted without launching Wine.
func runPlan(t *testing.T, runArgs ...string) string {
	t.Helper()
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18-test")

	m := internal.NewManifest(cfh, "p", runner)
	m.Apps = []internal.ManifestApp{{Name: "Paint.NET", Path: "Applications/Paint.NET", Exe: "paintdotnet.exe", ProgramFiles: true}}
	if err := m.Save(filepath.Join(cfh.Manifests, "p.toml")); err != nil {
		t.Fatal(err)
	}
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "p"))

	out := testutil.CaptureStdout(t, func() {
		if err := dispatch(append([]string{"cellar", "run", "-n"}, runArgs...)); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
	})
	return out
}

func TestRunSeparatorIsNotPassedToTheApp(t *testing.T) {
	out := runPlan(t, "p", "Paint.NET", "--", "-foo", "--bar")
	if !strings.Contains(out, "paintdotnet.exe -foo --bar") {
		t.Errorf("app args wrong, want `paintdotnet.exe -foo --bar`:\n%s", out)
	}
	if strings.Contains(out, " -- -foo") {
		t.Errorf("the -- separator was passed through to the app:\n%s", out)
	}
}

func TestRunSeparatorBeforeAppName(t *testing.T) {
	// nothing before the -- means "first app in the manifest", args still land
	out := runPlan(t, "p", "--", "-x")
	if !strings.Contains(out, "paintdotnet.exe -x") {
		t.Errorf("want `paintdotnet.exe -x`:\n%s", out)
	}
}

func TestRunKeepsArgsWithoutSeparator(t *testing.T) {
	out := runPlan(t, "p", "Paint.NET", "-flaggy")
	if !strings.Contains(out, "paintdotnet.exe -flaggy") {
		t.Errorf("want `paintdotnet.exe -flaggy`:\n%s", out)
	}
}

func TestRunSeparatorKeepsOrderAndDuplicates(t *testing.T) {
	out := runPlan(t, "p", "Paint.NET", "-a", "--", "-b", "-a")
	if !strings.Contains(out, "paintdotnet.exe -a -b -a") {
		t.Errorf("want `paintdotnet.exe -a -b -a`:\n%s", out)
	}
}

func TestRunDryRunFlagMustPrecedePositionals(t *testing.T) {
	// documented wart: flags after the prefix belong to the app, so -n there is
	// an app argument. Asserting it pins the behaviour rather than hiding it.
	out := runPlan(t, "p", "Paint.NET", "-n")
	if !strings.Contains(out, "paintdotnet.exe -n") {
		t.Errorf("want `-n` forwarded to the app:\n%s", out)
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

// Users write flags after the argument; stdlib flag stops at the first
// positional, which used to drop them silently (a scaffolded manifest with
// runner = ""). Both orders must produce the same manifest.
func TestNewAcceptsFlagsInEitherOrder(t *testing.T) {
	for _, args := range [][]string{
		{"cellar", "new", "demo", "--runner", "System/Wine/x"},
		{"cellar", "new", "--runner", "System/Wine/x", "demo"},
	} {
		cfh := mustPool(t)
		if err := dispatch(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		m, err := internal.LoadManifest(filepath.Join(cfh.Manifests, "demo.toml"))
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if m.Runner != "System/Wine/x" {
			t.Errorf("%v wrote runner = %q", args, m.Runner)
		}
	}
}

func TestImportAcceptsFlagsAfterTheSource(t *testing.T) {
	cfh := mustPool(t)
	src := filepath.Join(cfh.Prefixes, "old")
	testutil.MakePrefix(t, src)

	if err := dispatch([]string{"cellar", "import", src, "--name", "copy", "--move", "keep"}); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, err := internal.LoadManifest(filepath.Join(cfh.Manifests, "copy.toml")); err != nil {
		t.Fatalf("--name was not honoured: %v", err)
	}
}

// A separator argument on a verb that has no application to run is a mistake,
// not something to ignore.
func TestStrayArgumentsAfterSeparatorAreRejected(t *testing.T) {
	mustPool(t)
	if err := dispatch([]string{"cellar", "verify", "p", "--", "oops"}); err == nil {
		t.Fatal("verify accepted an argument after --")
	}
}

// adoptOffers builds a prefix with one app in Program Files, nothing else.
func adoptFixture(t *testing.T) (internal.CellarFH, string) {
	t.Helper()
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18")

	m := internal.NewManifest(cfh, "pet", runner)
	if err := m.Save(filepath.Join(cfh.Manifests, "pet.toml")); err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(cfh.Prefixes, "pet")
	testutil.MakePrefix(t, prefix)
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/Program Files/Editor/editor.exe"), "MZ")
	testutil.WriteFile(t, filepath.Join(prefix, ".compose.toml"), "manifest = \"x\"\n")
	return cfh, prefix
}

func TestAdoptIsADryRunByDefault(t *testing.T) {
	cfh, _ := adoptFixture(t)
	before := testutil.PoolSnapshot(t, cfh.Root)

	if err := dispatch([]string{"cellar", "adopt", "pet"}); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if diffs := testutil.DiffSnapshots(before, testutil.PoolSnapshot(t, cfh.Root)); len(diffs) != 0 {
		t.Errorf("a dry run changed the pool:\n  %s", strings.Join(diffs, "\n  "))
	}
}

func TestAdoptExtractsAppsAndUpdatesTheManifest(t *testing.T) {
	cfh, prefix := adoptFixture(t)

	args := []string{"cellar", "adopt", "--apply",
		"--skip", "profile", "--skip", "fonts", "--skip", "libs",
		"--skip", "appdata", "--skip", "capture", "pet"}
	if err := dispatch(args); err != nil {
		t.Fatalf("adopt: %v", err)
	}

	extracted := filepath.Join(cfh.Applications, "Editor", "editor.exe")
	if !internal.FileExists(extracted) {
		t.Fatalf("payload not extracted to %s", extracted)
	}
	if target, err := os.Readlink(filepath.Join(prefix, "drive_c/Program Files/Editor")); err != nil || target != filepath.Dir(extracted) {
		t.Errorf("Program Files link -> %q (%v)", target, err)
	}
	m, err := internal.LoadManifest(filepath.Join(cfh.Manifests, "pet.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Apps) != 1 || m.Apps[0].Name != "Editor" || m.Apps[0].Path != "Applications/Editor" {
		t.Errorf("manifest apps = %+v, want Editor at Applications/Editor", m.Apps)
	}
}

func TestAdoptRefusesALauncherManagedPrefix(t *testing.T) {
	cfh, _ := adoptFixture(t)
	m, err := internal.LoadManifest(filepath.Join(cfh.Manifests, "pet.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m.Launcher = "/usr/local/bin/osu-wine"
	if err := m.Save(filepath.Join(cfh.Manifests, "pet.toml")); err != nil {
		t.Fatal(err)
	}

	err = dispatch([]string{"cellar", "adopt", "--apply", "pet"})
	if err == nil || !strings.Contains(err.Error(), "launcher-managed") {
		t.Fatalf("adopt on a launcher-managed prefix = %v, want a refusal", err)
	}
}

func TestAdoptRejectsAnUnknownStep(t *testing.T) {
	mustPool(t)
	if err := dispatch([]string{"cellar", "adopt", "--skip", "everything", "pet"}); err == nil {
		t.Fatal("an unknown --skip step was accepted")
	}
}

// The whole chain in one go: after adopt --apply, verify has nothing to say about
// the state adopt was supposed to capture.
func TestAdoptCapturesEverythingVerifyWouldReport(t *testing.T) {
	cfh, prefix := adoptFixture(t)
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/Games/Rogue/save.dat"), "progress")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/loose.ini"), "[x]")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/Public/Documents/pub.txt"), "pub")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/Installer/cache.msi"), "msi")

	err := dispatch([]string{"cellar", "adopt", "--apply",
		"--skip", "fonts", "--skip", "libs", "--skip", "capture", "pet"})
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}

	// Apps, profile, cache and anomalies all landed in the pool.
	for _, rel := range []string{
		filepath.Join(cfh.Applications, "Editor/editor.exe"),
		filepath.Join(cfh.ProfileDir("pet"), "Public/Documents/pub.txt"),
		filepath.Join(cfh.CacheDir("pet"), "windows/Installer/cache.msi"),
		filepath.Join(cfh.Applications, "Games/Rogue/save.dat"),
		filepath.Join(cfh.AnomalyDir("pet"), "loose.ini"),
	} {
		if !internal.FileExists(rel) {
			t.Errorf("not in the pool: %s", rel)
		}
	}

	m, err := internal.LoadManifest(filepath.Join(cfh.Manifests, "pet.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// Applications runs first, so C:\Games is an app rather than an anomaly; only
	// what is not app-shaped reaches the sweep.
	parents := map[string]string{}
	for _, app := range m.Apps {
		parents[app.Name] = app.Parent
	}
	if parents["Editor"] != "Program Files" || parents["Games"] != "." {
		t.Errorf("app parents = %v, want Editor under Program Files and Games at the root", parents)
	}

	report := internal.InspectDrift(cfh, m, prefix)
	if len(report.UnexternalizedProfile) != 0 {
		t.Errorf("profile still loose: %v", report.UnexternalizedProfile)
	}
	if len(report.UnexternalizedCache) != 0 {
		t.Errorf("cache still loose: %v", report.UnexternalizedCache)
	}
	if len(report.Anomalies) != 0 {
		t.Errorf("anomalies still loose: %v", report.Anomalies)
	}
}

// `cellar adopt --profile` joins a persona: the directories move into it and the
// manifest records the name, so a rebuild presents the same home.
func TestAdoptCanJoinASharedProfile(t *testing.T) {
	cfh, prefix := adoptFixture(t)
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/bashh/Documents/plan.txt"), "plan")

	if err := dispatch([]string{"cellar", "adopt", "--apply", "--profile", "work",
		"--skip", "fonts", "--skip", "libs", "--skip", "appdata",
		"--skip", "cache", "--skip", "anomalies", "--skip", "capture", "pet"}); err != nil {
		t.Fatalf("adopt: %v", err)
	}

	if got := testutil.ReadFile(t, filepath.Join(cfh.SharedProfileDir("work"), "Documents/plan.txt")); got != "plan" {
		t.Errorf("persona payload = %q", got)
	}
	if target, err := os.Readlink(filepath.Join(prefix, "drive_c/users/bashh/Documents")); err != nil {
		t.Errorf("Documents not linked to the persona: %v", err)
	} else if target != filepath.Join(cfh.SharedProfileDir("work"), "Documents") {
		t.Errorf("Documents -> %q", target)
	}

	m, err := internal.LoadManifest(filepath.Join(cfh.Manifests, "pet.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Profile != "work" {
		t.Errorf("manifest profile = %q, want work", m.Profile)
	}
	if report := internal.InspectDrift(cfh, m, prefix); len(report.ProfileIssues) != 0 {
		t.Errorf("profile issues = %v", report.ProfileIssues)
	}
}

func TestProfileVerbListsPersonas(t *testing.T) {
	cfh := mustPool(t)
	testutil.WriteFile(t, filepath.Join(cfh.SharedProfileDir("work"), "Documents/plan.txt"), "plan")

	out := testutil.CaptureStdout(t, func() {
		if err := dispatch([]string{"cellar", "profile", "--porcelain"}); err != nil {
			t.Fatalf("profile: %v", err)
		}
	})
	fields := strings.Split(strings.TrimSpace(out), "\t")
	if len(fields) != 3 || fields[0] != "work" || fields[1] != "Documents" {
		t.Errorf("porcelain record = %q, want work<TAB>Documents<TAB><bytes>", out)
	}
}

// nt_objectmount/nt_objectumount over a prefix that cannot start Wine: the view
// falls back to what is readable on disk, mounts, reads, and unmounts cleanly.
func TestNTObjectMountAndUmount(t *testing.T) {
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("no /dev/fuse here")
	}
	// The mount daemon is a re-exec of the real binary, so the test builds one.
	binary := filepath.Join(t.TempDir(), "cellar")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Skipf("cannot build the binary here: %v", err)
	}
	t.Setenv("CELLAR_SELF", binary)

	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)
	m := internal.NewManifest(cfh, "p", "System/Wine/none")
	if err := m.Save(filepath.Join(cfh.Manifests, "p.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prefix, "dosdevices"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(prefix, "drive_c"), filepath.Join(prefix, "dosdevices", "c:")); err != nil {
		t.Fatal(err)
	}

	if err := dispatch([]string{"cellar", "--root", cfh.Root, "nt_objectmount", "p"}); err != nil {
		t.Skipf("mount refused here: %v", err)
	}
	mountpoint := cfh.NTObjectsDir("p")
	defer func() { _ = dispatch([]string{"cellar", "--root", cfh.Root, "nt_objectumount", "p"}) }()

	// No Wine in this fixture, so the offline view is what appears.
	entries, err := os.ReadDir(mountpoint)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	found := false
	for _, name := range names {
		if name == ".offline" {
			found = true
		}
	}
	if !found {
		t.Errorf("no .offline marker in an offline view; got %v", names)
	}
	if target, err := os.Readlink(filepath.Join(mountpoint, "??", "c:")); err != nil {
		t.Errorf("drive letter missing from the offline view: %v", err)
	} else if target != filepath.Join(prefix, "drive_c") {
		// A drive letter from the offline view points at the host directory the
		// dosdevices symlink names.
		t.Errorf("c: -> %q", target)
	}

	if err := dispatch([]string{"cellar", "--root", cfh.Root, "nt_objectumount", "p"}); err != nil {
		t.Fatalf("umount: %v", err)
	}
	if _, err := os.Stat(mountpoint); !os.IsNotExist(err) {
		t.Error("mountpoint was not removed")
	}
	// The container stays: it is part of the pool's shape, not part of the view.
	if info, err := os.Stat(cfh.NTObjects); err != nil || !info.IsDir() {
		t.Errorf("the NT Objects container should outlive the mount: %v", err)
	}
}

package compose

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
	"time"

	"Cellar/internal/migrate"
)

func TestEnsureDirAndLinkTarget(t *testing.T) {
	base := t.TempDir()

	// dry run: nothing appears on disk
	if err := internal.EnsureDir(filepath.Join(base, "made"), true); err != nil {
		t.Fatalf("ensureDir dry run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "made")); !os.IsNotExist(err) {
		t.Fatal("dry run created a directory")
	}
	if err := internal.EnsureDir(filepath.Join(base, "made"), false); err != nil {
		t.Fatalf("ensureDir: %v", err)
	}
	if st, err := os.Stat(filepath.Join(base, "made")); err != nil || !st.IsDir() {
		t.Fatalf("directory not created: %v", err)
	}

	// linkTarget replaces an existing link without following it
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := linkTarget(target, link, true); err != nil {
		t.Fatalf("linkTarget dry run: %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatal("dry run created a symlink")
	}
	if err := linkTarget(target, link, false); err != nil {
		t.Fatalf("linkTarget: %v", err)
	}
	if got, _ := os.Readlink(link); got != target {
		t.Fatalf("link -> %q, want %q", got, target)
	}
}

func TestInjectDLLsOnlyLinksDLLs(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src")
	testutil.WriteFile(t, filepath.Join(src, "a.dll"), "MZ")
	testutil.WriteFile(t, filepath.Join(src, "b.DLL"), "MZ") // case-insensitive
	testutil.WriteFile(t, filepath.Join(src, "notes.txt"), "no")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(base, "dst")
	if err := injectDLLs(src, dst, false); err != nil {
		t.Fatalf("injectDLLs: %v", err)
	}

	for _, name := range []string{"a.dll", "b.DLL"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); err != nil {
			t.Errorf("%s was not linked: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dst, "notes.txt")); !os.IsNotExist(err) {
		t.Error("a non-DLL was linked")
	}
}

func TestInjectDLLsMissingSourceIsNotFatal(t *testing.T) {
	base := t.TempDir()
	if err := injectDLLs(filepath.Join(base, "nope"), filepath.Join(base, "dst"), false); err != nil {
		t.Fatalf("a missing component source should warn, not fail: %v", err)
	}
}

func TestInjectFontsFiltersExtensions(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src")
	testutil.WriteFile(t, filepath.Join(src, "a.ttf"), "f")
	testutil.WriteFile(t, filepath.Join(src, "b.OTF"), "f")
	testutil.WriteFile(t, filepath.Join(src, "c.woff"), "f")

	dst := filepath.Join(base, "dst")
	if err := injectFonts(src, dst, false); err != nil {
		t.Fatalf("injectFonts: %v", err)
	}
	for _, name := range []string{"a.ttf", "b.OTF"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); err != nil {
			t.Errorf("%s not linked: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dst, "c.woff")); !os.IsNotExist(err) {
		t.Error("woff was linked as a Wine font")
	}
}

func TestLinkAppDataCreatesBothSides(t *testing.T) {
	cfh := mustPool(t)
	linkPath := filepath.Join(cfh.Prefixes, "p", "drive_c/users/tester/AppData/Local/Editor")

	if err := linkAppData(cfh, "Internal/Editor", linkPath, false); err != nil {
		t.Fatalf("linkAppData: %v", err)
	}

	tgt := filepath.Join(cfh.SupportApplications, "Internal/Editor")
	if st, err := os.Stat(tgt); err != nil || !st.IsDir() {
		t.Fatalf("support target not created: %v", err)
	}
	if got, err := os.Readlink(linkPath); err != nil || got != tgt {
		t.Fatalf("link -> %q (%v), want %q", got, err, tgt)
	}
}

func TestResolveComposeUser(t *testing.T) {
	if got := resolveComposeUser("tester"); got != "tester" {
		t.Errorf("manifest user not used: %q", got)
	}

	// falls back to the current user rather than an empty string
	if got := resolveComposeUser(""); got == "" {
		t.Error("empty user produced an empty account name")
	}
}

func TestFindWinetricksPrecedence(t *testing.T) {
	cfh := mustPool(t)

	t.Run("env wins", func(t *testing.T) {
		t.Setenv("WINETRICKS", "/custom/winetricks")
		if got := findWinetricks(cfh); got != "/custom/winetricks" {
			t.Errorf("got %q, want the WINETRICKS value", got)
		}
	})

	t.Run("bundled copy", func(t *testing.T) {
		t.Setenv("WINETRICKS", "")
		bundled := filepath.Join(cfh.System, "Winetricks/20260125/winetricks")
		if err := os.MkdirAll(filepath.Dir(bundled), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bundled, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := findWinetricks(cfh); got != bundled {
			t.Errorf("got %q, want the bundled winetricks", got)
		}
	})
}

func TestIsExecutable(t *testing.T) {
	base := t.TempDir()
	plain := filepath.Join(base, "plain")
	testutil.WriteFile(t, plain, "x")
	if internal.IsExecutable(plain) {
		t.Error("a non-executable file was accepted")
	}
	if err := os.Chmod(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if !internal.IsExecutable(plain) {
		t.Error("an executable file was rejected")
	}
	if internal.IsExecutable(base) {
		t.Error("a directory was accepted as executable")
	}
	if internal.IsExecutable(filepath.Join(base, "missing")) {
		t.Error("a missing file was accepted")
	}
}

func TestWriteComposeStampFeedsDetectApps(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	manifestPath := filepath.Join(cfh.Manifests, "demo.toml")
	testutil.WriteFile(t, manifestPath, "runner = \"r\"\n")

	m := internal.NewManifest(cfh, "demo", "System/Wine/x")
	if err := writeComposeStamp(prefix, manifestPath, m, []string{"Editor", "Loose"}); err != nil {
		t.Fatalf("writeComposeStamp: %v", err)
	}

	// the stamp is TOML now, decoded rather than hunted for with Contains
	stamp, err := internal.ReadComposeStamp(prefix)
	if err != nil {
		t.Fatalf("stamp not written: %v", err)
	}
	if stamp.Manifest != manifestPath || stamp.Runner != "System/Wine/x" || stamp.Arch != "win64" {
		t.Errorf("stamp = %+v", stamp)
	}
	if len(stamp.Apps) != 2 || stamp.Apps[0] != "Editor" {
		t.Errorf("stamp apps = %v", stamp.Apps)
	}
	if stamp.ManifestSHA256 == "" || stamp.Composed.IsZero() {
		t.Errorf("stamp is missing its digest or timestamp: %+v", stamp)
	}
	if internal.FileExists(internal.LegacyComposeStampPath(prefix)) {
		t.Error("the legacy .compose.lock was left behind next to the new stamp")
	}

	// the stamp is how an imported prefix learns about apps it cannot see as links
	if apps := internal.DetectApps(cfh, prefix); len(apps) != 2 {
		t.Errorf("DetectApps read %d apps from the stamp, want 2", len(apps))
	}
}

// mustPool builds a throwaway pool and its layout handle.
func mustPool(t *testing.T) internal.CellarFH {
	t.Helper()
	cfh, err := internal.NewCellarFH(testutil.NewPool(t))
	if err != nil {
		t.Fatalf("NewCellarFH: %v", err)
	}
	// A pool fixture starts as a real pool: compose lays the hierarchy down, and a
	// test that asserts "compose changed nothing" must not be measuring that.
	if err := internal.EnsurePoolDirs(cfh); err != nil {
		t.Fatalf("EnsurePoolDirs: %v", err)
	}
	return cfh
}

// petPrefix builds a prefix holding registry state beyond its core. With trust,
// the core carries provenance, which is what makes it a usable reference.
func petPrefix(t *testing.T, trust bool) (internal.CellarFH, string) {
	t.Helper()
	cfh := mustPool(t)
	runner := testutil.MakeRunner(t, cfh.Root, "11.18")

	m := internal.NewManifest(cfh, "pet", runner)
	m.Apps = []internal.ManifestApp{{Name: "PetApp", Path: "Applications/PetApp", Exe: "pet.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "pet.toml")); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfh.Applications, "PetApp", "pet.exe"), "MZ")

	prefix := filepath.Join(cfh.Prefixes, "pet")
	testutil.MakePrefix(t, prefix)
	testutil.WriteFile(t, filepath.Join(prefix, ".compose.lock"), "composed\n")
	for _, h := range []struct{ name, file string }{
		{"system", filepath.Join(prefix, "system.reg")},
		{"user", filepath.Join(prefix, "user.reg")},
	} {
		testutil.Hive(t, h.file, `Software\PetApp`, map[string]string{"licence": `"abc"`})
		testutil.WriteFile(t, filepath.Join(cfh.CoreDir("pet"), h.name+".reg"), testutil.ReadFile(t, h.file))
	}
	if trust {
		// the core is only a reference when it says where it came from
		if err := internal.SaveCoreMeta(cfh, "pet", internal.CoreMeta{
			Fresh: true, Runner: "System/Wine/11.18", Arch: "win64", Created: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return cfh, prefix
}

func TestRebuildRefusesAPetPrefix(t *testing.T) {
	cfh, prefix := petPrefix(t, false)

	err := Run(cfh, Options{Name: "pet", Rebuild: true})
	if err == nil {
		t.Fatal("rebuild of a pet prefix was allowed")
	}
	if !strings.Contains(err.Error(), "refusing to --rebuild") {
		t.Fatalf("wrong error: %v", err)
	}
	if !strings.Contains(err.Error(), "--force") {
		t.Errorf("the refusal should say how to override it: %v", err)
	}
	// the check must come before the removal, not after
	if !internal.DirExists(prefix) {
		t.Fatal("the prefix was deleted before the refusal")
	}
}

func TestRebuildForceDiscardsAPetPrefix(t *testing.T) {
	cfh, _ := petPrefix(t, false)

	// no runner is installed in this pool, so compose fails at wineboot; what
	// matters is that the drift gate did not stop it.
	err := Run(cfh, Options{Name: "pet", Rebuild: true, Force: true})
	if err != nil && strings.Contains(err.Error(), "refusing to --rebuild") {
		t.Fatalf("--force did not override the gate: %v", err)
	}
}

// With provenance, the core itself is the description: zero drift means a
// rebuild reproduces the prefix, and fragments are not required.
func TestRebuildAllowedWhenTheCoreIsTrustedAndDriftIsZero(t *testing.T) {
	cfh, _ := petPrefix(t, true)

	err := Run(cfh, Options{Name: "pet", Rebuild: true})
	if err != nil && strings.Contains(err.Error(), "refusing to --rebuild") {
		t.Fatalf("a trusted, undrifted prefix was refused: %v", err)
	}
}

// The core is the state before use, so only a fresh compose may write it.
func TestCoreIsWrittenOnlyWhenComposingFresh(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)
	testutil.Hive(t, filepath.Join(prefix, "system.reg"), `Software\Demo`, map[string]string{"v": `"1"`})

	// fresh: core appears under Support/Prefixes/Core
	if err := setupCoreAndTemp(cfh, prefix, filepath.Join(prefix, "drive_c/users/u"), internal.NewManifest(cfh, "demo", "System/Wine/x"), "wine", true, false); err != nil {
		t.Fatal(err)
	}
	core := filepath.Join(cfh.CoreDir("demo"), "system.reg")
	if !internal.FileExists(core) {
		t.Fatalf("fresh compose did not write the core: %s", core)
	}

	// refresh of a populated prefix: the core must not absorb the drift
	testutil.Hive(t, filepath.Join(prefix, "system.reg"), `Software\AddedLater`, map[string]string{"v": `"2"`})
	if err := setupCoreAndTemp(cfh, prefix, filepath.Join(prefix, "drive_c/users/u"), internal.NewManifest(cfh, "demo", "System/Wine/x"), "wine", false, false); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ReadFile(t, core); strings.Contains(got, "AddedLater") {
		t.Error("refreshing a populated prefix overwrote the core with drifted state")
	}
}

// Deleting the cache must never change behaviour: the core is not cache.
func TestCoreSurvivesDeletingTheCache(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)
	if err := setupCoreAndTemp(cfh, prefix, filepath.Join(prefix, "drive_c/users/u"), internal.NewManifest(cfh, "demo", "System/Wine/x"), "wine", true, false); err != nil {
		t.Fatal(err)
	}

	before := map[string]string{
		"system": cfh.CoreHive("demo", "system"),
		"user":   cfh.CoreHive("demo", "user"),
	}
	if err := os.RemoveAll(cfh.SupportCaches); err != nil {
		t.Fatal(err)
	}
	for hive, path := range before {
		if got := cfh.CoreHive("demo", hive); got != path {
			t.Errorf("%s core moved after deleting the cache: %q -> %q", hive, path, got)
		}
		if !internal.FileExists(path) {
			t.Errorf("%s core vanished with the cache", hive)
		}
	}
}

// One fact, one path: a core left in the legacy location is invisible to readers
// until it is migrated, so nothing can silently read a stale copy.
func TestCoreHiveHasNoLegacyFallback(t *testing.T) {
	cfh := mustPool(t)
	testutil.WriteFile(t, cfh.LegacyCoreHive("old", "system"), "WINE REGISTRY Version 2\n")

	want := filepath.Join(cfh.CoreDir("old"), "system.reg")
	if got := cfh.CoreHive("old", "system"); got != want {
		t.Fatalf("CoreHive = %q, want %q (no fallback)", got, want)
	}
	if internal.FileExists(want) {
		t.Fatal("CoreHive should not create anything")
	}
}

// A whole-prefix capture has to be applied, or capture is inert: compose seeds
// Support/Prefixes/Registries/<prefix> into the prefix hives.
func TestComposeSeedsAPrefixFragment(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	testutil.MakePrefix(t, prefix)
	m := internal.NewManifest(cfh, "pet", "System/Wine/11.18")

	testutil.Hive(t, filepath.Join(cfh.SupportPrefixesRegistries, "pet", "User.reg"),
		`Software\Captured`, map[string]string{"licence": `"abc"`})
	testutil.Hive(t, filepath.Join(cfh.SupportPrefixesRegistries, "pet", "System.reg"),
		`Software\Captured`, map[string]string{"machine": `"yes"`})

	if err := seedPrefixFragment(cfh, prefix, m, false); err != nil {
		t.Fatal(err)
	}
	for hive, want := range map[string]string{"user.reg": "licence", "system.reg": "machine"} {
		got := testutil.ReadFile(t, filepath.Join(prefix, hive))
		if !strings.Contains(got, want) {
			t.Errorf("%s did not get the captured value %q:\n%s", hive, want, got)
		}
	}

	// and it does not prune what the hive already holds
	if err := seedPrefixFragment(cfh, prefix, m, false); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ReadFile(t, filepath.Join(prefix, "user.reg")); !strings.Contains(got, "licence") {
		t.Error("re-seeding dropped the value")
	}
}

// A mount is a symlink in the pool, so a drive letter pointing at it is valid
// outside a session too.
func TestComposeLinksMounts(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "m")
	testutil.MakePrefix(t, prefix)
	host := t.TempDir()

	m := internal.NewManifest(cfh, "m", "System/Wine/x")
	m.Mounts = map[string]string{"games": host}

	if err := linkMounts(cfh, prefix, m, false); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(cfh.MountsDir("m"), "games")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("mount not linked: %v", err)
	}
	if target != host {
		t.Errorf("mount points at %q, want %q", target, host)
	}
}

// A dosdevice is recreated from the manifest, and never clobbers c:/z:.
func TestComposeAppliesDOSDevices(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "d")
	testutil.MakePrefix(t, prefix)

	target := filepath.Join(cfh.MountsDir("d"), "games")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := migrate.ApplyDOSMaps(prefix, map[string]string{"e": target, "c": "/tmp/nope"}, false); err != nil {
		t.Fatal(err)
	}

	got, err := os.Readlink(filepath.Join(prefix, "dosdevices", "e:"))
	if err != nil {
		t.Fatalf("dosdevice e: not created: %v", err)
	}
	if got != target {
		t.Errorf("e: -> %q, want %q", got, target)
	}
	if internal.FileExists(filepath.Join(prefix, "dosdevices", "c:")) {
		t.Error("c: was overwritten")
	}
}

// LocalLow is Windows' fourth AppData location (low-integrity processes, and
// Unity's persistentDataPath). It lives in Protected/ like the others live in
// Internal/Private/Public.
func TestComposeLinksLocalLow(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)
	userDir := filepath.Join(prefix, "drive_c/users", "alice")

	testutil.WriteFile(t, filepath.Join(cfh.SupportApplications, "Protected", "Game", "save.dat"), "x")
	m := internal.NewManifest(cfh, "p", "System/Wine/x")
	m.WineUser = "alice"
	m.AppData = []internal.ManifestAppData{{App: "Game", LocalLow: "Protected/Game"}}

	if err := linkAppDataEntries(cfh, prefix, userDir, m, false); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(userDir, "AppData/LocalLow/Game")
	if target, err := os.Readlink(link); err != nil {
		t.Fatalf("LocalLow not linked: %v", err)
	} else if target != filepath.Join(cfh.SupportApplications, "Protected", "Game") {
		t.Errorf("LocalLow -> %q", target)
	}
}

// A prefix that does not use Mono says so in its own user hive, so that anything
// opening it later — winecfg, a wine command typed by hand — does not offer to
// download it.
func TestDisableMonoPromptsWritesTheOverrides(t *testing.T) {
	prefix := t.TempDir()
	testutil.Hive(t, filepath.Join(prefix, "user.reg"), `Software\Wine`, map[string]string{"Version": `"10.0"`})

	if err := disableMonoPrompts(prefix, false); err != nil {
		t.Fatalf("disableMonoPrompts: %v", err)
	}

	body := testutil.ReadFile(t, filepath.Join(prefix, "user.reg"))
	for _, want := range []string{`[Software\\Wine\\DllOverrides]`, `"mscoree"="disabled"`, `"mshtml"="disabled"`} {
		if !strings.Contains(body, want) {
			t.Errorf("user.reg is missing %s:\n%s", want, body)
		}
	}
	// The rest of the hive is untouched: this is a seed, not a rewrite.
	if !strings.Contains(body, `"Version"="10.0"`) {
		t.Error("the existing hive content was lost")
	}
}

func TestDisableMonoPromptsDryRunChangesNothing(t *testing.T) {
	prefix := t.TempDir()
	testutil.Hive(t, filepath.Join(prefix, "user.reg"), `Software\Wine`, map[string]string{"Version": `"10.0"`})
	before := testutil.ReadFile(t, filepath.Join(prefix, "user.reg"))

	if err := disableMonoPrompts(prefix, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if after := testutil.ReadFile(t, filepath.Join(prefix, "user.reg")); after != before {
		t.Error("a dry run changed the hive")
	}
}

// A prefix that already has an opinion about mscoree keeps it: `*mscoree=native`
// means an installed .NET Framework answers for it, and overwriting that would
// break every .NET app in the prefix.
func TestDisableMonoPromptsLeavesAnExistingOverrideAlone(t *testing.T) {
	prefix := t.TempDir()
	testutil.Hive(t, filepath.Join(prefix, "user.reg"), `Software\Wine\DllOverrides`, map[string]string{
		"*mscoree": `"native"`,
	})
	before := testutil.ReadFile(t, filepath.Join(prefix, "user.reg"))

	if err := disableMonoPrompts(prefix, false); err != nil {
		t.Fatalf("disableMonoPrompts: %v", err)
	}
	if after := testutil.ReadFile(t, filepath.Join(prefix, "user.reg")); after != before {
		t.Errorf("a prefix with an existing mscoree override was changed:\n%s", after)
	}
}

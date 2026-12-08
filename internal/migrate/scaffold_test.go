package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal/testutil"
)

// makeSkeleton builds the parts of a prefix every pass expects to find.
func makeSkeleton(t *testing.T, prefix string) {
	t.Helper()
	for _, rel := range []string{
		"drive_c/windows/system32",
		"drive_c/windows/syswow64",
		"drive_c/windows/temp",
		"drive_c/Program Files",
		"drive_c/users/alice/AppData/Local",
		"drive_c/users/alice/AppData/Roaming",
		"drive_c/users/alice/AppData/LocalLow",
		"drive_c/users/Public",
		"dosdevices",
	} {
		if err := os.MkdirAll(filepath.Join(prefix, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/system32/kernel32.dll"), "stub")
}

func TestAnomaliesSweepsUnclaimedPathsAndLinksThemBack(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)

	// Three shapes of state no other rule claims: a rogue app directory at the
	// drive root, a loose file beside it, and a file in a user's home.
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/Games/Rogue/save.dat"), "progress")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/rogue.ini"), "[x]")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/notes.txt"), "notes")
	// Scaffolding and other rules' territory must not move.
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/system32/kernel32.dll"), "stub")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/system32/ntdll.dll"), "stub")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/Documents/keep.txt"), "keep")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/Public/Desktop/desktop.ini"), "noise")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/NTUSER.DAT"), "hive")

	res, err := Anomalies(cfh, AnomaliesOptions{PrefixName: "pet", PrefixDir: prefix})
	if err != nil {
		t.Fatalf("Anomalies: %v", err)
	}

	want := map[string]bool{"Games": true, "rogue.ini": true, "users/alice/notes.txt": true}
	for _, moved := range res.Moved {
		if !want[moved] {
			t.Errorf("moved something no rule should have let through: %q", moved)
		}
		delete(want, moved)
	}
	if len(want) != 0 {
		t.Errorf("not swept: %v (got %v)", want, res.Moved)
	}

	// Highest boundary: the whole rogue tree moved in one piece, so anything
	// written into C:\\Games\\ later lands in the pool too.
	if got := testutil.ReadFile(t, filepath.Join(cfh.AnomalyDir("pet"), "Games/Rogue/save.dat")); got != "progress" {
		t.Errorf("save.dat in the pool = %q", got)
	}
	if target, err := os.Readlink(filepath.Join(prefix, "drive_c/Games")); err != nil {
		t.Errorf("Games is not a symlink: %v", err)
	} else if target != filepath.Join(cfh.AnomalyDir("pet"), "Games") {
		t.Errorf("Games -> %q", target)
	}

	// A fresh compose has none of those paths, so LinkAnomalies has to recreate them.
	for _, rel := range []string{"Games", "rogue.ini", "users/alice/notes.txt"} {
		if err := os.RemoveAll(filepath.Join(prefix, "drive_c", rel)); err != nil {
			t.Fatalf("remove %s: %v", rel, err)
		}
	}
	if err := LinkAnomalies(cfh, "pet", prefix, false); err != nil {
		t.Fatalf("LinkAnomalies: %v", err)
	}
	for _, rel := range []string{"Games", "rogue.ini", "users/alice/notes.txt"} {
		if got, err := os.Readlink(filepath.Join(prefix, "drive_c", rel)); err != nil {
			t.Errorf("%s not relinked: %v", rel, err)
		} else if !strings.HasPrefix(got, cfh.AnomalyDir("pet")) {
			t.Errorf("%s -> %q, want a link into Anomalies", rel, got)
		}
	}
}

func TestAnomaliesDryRunMovesNothing(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/rogue.ini"), "[x]")

	res, err := Anomalies(cfh, AnomaliesOptions{PrefixName: "pet", PrefixDir: prefix, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Moved) != 1 {
		t.Errorf("dry run reported %v, want one path", res.Moved)
	}
	if info, err := os.Lstat(filepath.Join(prefix, "drive_c/rogue.ini")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Error("dry run replaced the file with a symlink")
	}
	if _, err := os.Stat(cfh.AnomalyDir("pet")); !os.IsNotExist(err) {
		t.Error("dry run created the anomaly directory")
	}
}

func TestCacheExternalizesInstallerAndTemp(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)

	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/Installer/cache.msi"), "msi")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/temp/left.tmp"), "tmp")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/AppData/Local/Temp/u.tmp"), "tmp")

	res, err := Cache(cfh, CacheOptions{PrefixName: "pet", PrefixDir: prefix, WineUser: "alice"})
	if err != nil {
		t.Fatalf("Cache: %v", err)
	}
	if len(res.Moved) != 3 {
		t.Errorf("moved = %v, want windows/Installer, windows/temp, users/alice/AppData/Local/Temp", res.Moved)
	}

	// A repair cache is the reason this exists: it must survive in the pool.
	if got := testutil.ReadFile(t, filepath.Join(cfh.CacheDir("pet"), "windows/Installer/cache.msi")); got != "msi" {
		t.Errorf("msi in the pool = %q", got)
	}
	for _, rel := range []string{"windows/Installer", "windows/temp", "users/alice/AppData/Local/Temp"} {
		if _, err := os.Readlink(filepath.Join(prefix, "drive_c", rel)); err != nil {
			t.Errorf("%s is not a symlink: %v", rel, err)
		}
	}

	// After a rebuild the links have to come back, including for a user temp that
	// a fresh wineboot does not create.
	for _, rel := range []string{"windows/Installer", "windows/temp", "users/alice/AppData/Local/Temp"} {
		if err := os.Remove(filepath.Join(prefix, "drive_c", rel)); err != nil {
			t.Fatal(err)
		}
	}
	if err := LinkCache(cfh, "pet", prefix, "alice", false); err != nil {
		t.Fatalf("LinkCache: %v", err)
	}
	for _, rel := range []string{"windows/Installer", "windows/temp", "users/alice/AppData/Local/Temp"} {
		if _, err := os.Readlink(filepath.Join(prefix, "drive_c", rel)); err != nil {
			t.Errorf("%s not relinked: %v", rel, err)
		}
	}
}

func TestApplicationsExtractsDriveRootApps(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/GOG Games/Game/game.exe"), "MZ")

	res, err := Applications(cfh, ApplicationsOptions{PrefixName: "pet", PrefixDir: prefix})
	if err != nil {
		t.Fatalf("Applications: %v", err)
	}
	// A drive-root install becomes one app named after the directory it occupies:
	// C:\\GOG Games\\ is the app as far as the pool is concerned.
	var found bool
	for _, app := range res.Apps {
		if app.Name == "GOG Games" {
			found = true
			if app.ProgramDir != driveCRoot {
				t.Errorf("ProgramDir = %q, want the drive root", app.ProgramDir)
			}
		}
	}
	if !found {
		t.Fatalf("GOG Games was not extracted; got %+v", res.Apps)
	}
	if got := testutil.ReadFile(t, filepath.Join(cfh.Applications, "GOG Games/Game/game.exe")); got != "MZ" {
		t.Errorf("payload = %q", got)
	}
	if target, err := os.Readlink(filepath.Join(prefix, "drive_c/GOG Games")); err != nil {
		t.Errorf("GOG Games is not a symlink: %v", err)
	} else if target != filepath.Join(cfh.Applications, "GOG Games") {
		t.Errorf("GOG Games -> %q", target)
	}

	// windows/, users/ and ProgramData are not app payloads.
	res, err = Applications(cfh, ApplicationsOptions{PrefixName: "pet", PrefixDir: prefix, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range res.Apps {
		if strings.EqualFold(app.Name, "windows") || strings.EqualFold(app.Name, "users") {
			t.Errorf("scaffolding was treated as an app: %q", app.Name)
		}
	}
}

func TestProfileTakesEveryNonEmptyHomeDirectory(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)

	// Cross-platform apps keep dotdirs in the home; Public is a shared home and
	// its Documents are state exactly like a per-user one.
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/.config/app/conf"), "cfg")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/Public/Documents/pub.txt"), "pub")
	// AppData, Temp and the junctions belong to others; NTUSER.DAT is Wine's.
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/AppData/Local/App/cache.bin"), "x")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/Temp/scratch"), "x")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/NTUSER.DAT"), "hive")

	res, err := Profile(cfh, ProfileOptions{PrefixName: "pet", PrefixDir: prefix})
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	moved := map[string]bool{".config": true, "Documents": true}
	for _, name := range res.Moved {
		if !moved[name] {
			t.Errorf("moved %q, want only .config and Documents", name)
		}
		delete(moved, name)
	}
	if len(moved) != 0 {
		t.Errorf("not extracted: %v (got %v)", moved, res.Moved)
	}

	if got := testutil.ReadFile(t, filepath.Join(cfh.ProfileDir("pet"), "alice/.config/app/conf")); got != "cfg" {
		t.Errorf("dotdir payload = %q", got)
	}
	if got := testutil.ReadFile(t, filepath.Join(cfh.ProfileDir("pet"), "Public/Documents/pub.txt")); got != "pub" {
		t.Errorf("Public payload = %q", got)
	}
	if info, err := os.Lstat(filepath.Join(prefix, "drive_c/users/alice/NTUSER.DAT")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Error("NTUSER.DAT was moved; it is Wine's own file")
	}

	// compose puts them back, Public included.
	for _, rel := range []string{"alice/.config", "Public/Documents"} {
		if err := os.RemoveAll(filepath.Join(prefix, "drive_c/users", rel)); err != nil {
			t.Fatal(err)
		}
	}
	if err := LinkProfile(cfh, "pet", prefix, false); err != nil {
		t.Fatalf("LinkProfile: %v", err)
	}
	for _, rel := range []string{"alice/.config", "Public/Documents"} {
		if _, err := os.Readlink(filepath.Join(prefix, "drive_c/users", rel)); err != nil {
			t.Errorf("%s not relinked: %v", rel, err)
		}
	}
}

// A persona is one home presented to any number of prefixes: the whole point is
// that the second prefix sees what the first wrote.
func TestSharedProfileIsOneHomeForManyPrefixes(t *testing.T) {
	cfh := mustPool(t)
	testutil.WriteFile(t, filepath.Join(cfh.SharedProfileDir("work"), "Documents/plan.txt"), "plan")

	for _, name := range []string{"one", "two"} {
		prefix := filepath.Join(cfh.Prefixes, name)
		makeSkeleton(t, prefix)
		res, err := LinkSharedProfile(cfh, SharedOptions{
			PrefixName: name, PrefixDir: prefix, WineUser: "alice", ProfileName: "work",
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(res.Linked) != 1 || res.Linked[0] != "Documents" {
			t.Fatalf("%s: linked %v", name, res.Linked)
		}
	}

	// One target, so a save written through either prefix is the same file.
	two := filepath.Join(cfh.Prefixes, "two", "drive_c/users/alice/Documents/plan.txt")
	if got := testutil.ReadFile(t, two); got != "plan" {
		t.Errorf("second prefix does not see the persona: %q", got)
	}
	testutil.WriteFile(t, two, "edited by two")
	if got := testutil.ReadFile(t, filepath.Join(cfh.Prefixes, "one", "drive_c/users/alice/Documents/plan.txt")); got != "edited by two" {
		t.Errorf("first prefix does not see the edit: %q", got)
	}
}

func TestSharedProfileRefusesTwoHomesForOneDirectory(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)
	testutil.WriteFile(t, filepath.Join(cfh.SharedProfileDir("work"), "Documents/plan.txt"), "plan")
	// The prefix already extracted Documents for itself.
	testutil.WriteFile(t, filepath.Join(cfh.ProfileDir("pet"), "alice/Documents/own.txt"), "own")

	res, err := LinkSharedProfile(cfh, SharedOptions{
		PrefixName: "pet", PrefixDir: prefix, WineUser: "alice", ProfileName: "work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflict) != 1 || !strings.Contains(res.Conflict[0], "Documents") {
		t.Fatalf("conflicts = %v, want one about Documents", res.Conflict)
	}
	// It must not have linked anything for the conflicting directory either.
	if info, err := os.Lstat(filepath.Join(prefix, "drive_c/users/alice/Documents")); err == nil && info.Mode()&os.ModeSymlink != 0 {
		t.Error("a conflicting directory was linked anyway")
	}
}

func TestSharedProfileLeavesStateWrittenOutsideASession(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)
	testutil.WriteFile(t, filepath.Join(cfh.SharedProfileDir("work"), "Documents/plan.txt"), "plan")
	testutil.WriteFile(t, filepath.Join(prefix, "drive_c/users/alice/Documents/local.txt"), "local")

	res, err := LinkSharedProfile(cfh, SharedOptions{
		PrefixName: "pet", PrefixDir: prefix, WineUser: "alice", ProfileName: "work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warned) != 1 {
		t.Fatalf("warnings = %v, want one about Documents", res.Warned)
	}
	if got := testutil.ReadFile(t, filepath.Join(prefix, "drive_c/users/alice/Documents/local.txt")); got != "local" {
		t.Errorf("the unlinked directory was disturbed: %q", got)
	}
}

func TestMoveProfileDirsJoinsAPersona(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)
	testutil.WriteFile(t, filepath.Join(cfh.ProfileDir("pet"), "alice/Saved Games/slot1.sav"), "save")

	moved, err := MoveProfileDirs(cfh, "pet", "alice", "work", false)
	if err != nil {
		t.Fatalf("MoveProfileDirs: %v", err)
	}
	if len(moved) != 1 || moved[0] != "Saved Games" {
		t.Fatalf("moved = %v", moved)
	}
	if got := testutil.ReadFile(t, filepath.Join(cfh.SharedProfileDir("work"), "Saved Games/slot1.sav")); got != "save" {
		t.Errorf("persona payload = %q", got)
	}

	// Refuses to merge into a persona that already presents the directory: two
	// directories that mean the same thing is exactly what must not be merged.
	testutil.WriteFile(t, filepath.Join(cfh.ProfileDir("pet"), "alice/Saved Games/other.sav"), "other")
	if _, err := MoveProfileDirs(cfh, "pet", "alice", "work", false); err == nil {
		t.Error("a second move into the same persona directory was accepted")
	}
}

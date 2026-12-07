package internal

import (
	"os"
	"path/filepath"
	"testing"

	"Cellar/internal/testutil"
)

// symlinkOrSkip keeps the suite usable on filesystems without symlinks.
func TestDetectAppsFromProgramFilesAndDriveC(t *testing.T) {
	cfh := NewCellarFH(testutil.NewPool(t))
	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)

	// app with a C:\Program Files link (compose does this for program_files apps)
	appDir := filepath.Join(cfh.Applications, "Editor")
	testutil.WriteFile(t, filepath.Join(appDir, "editor.exe"), "MZ")
	testutil.SymlinkOrSkip(t, appDir, filepath.Join(prefix, "drive_c/Program Files/Editor"))

	// app linked straight under drive_c, with two exes and no name match
	looseDir := filepath.Join(cfh.Applications, "Loose")
	testutil.WriteFile(t, filepath.Join(looseDir, "aaa.exe"), "MZ")
	testutil.WriteFile(t, filepath.Join(looseDir, "bbb.exe"), "MZ")
	testutil.SymlinkOrSkip(t, looseDir, filepath.Join(prefix, "drive_c/Loose"))

	apps := DetectApps(cfh, prefix)
	byName := map[string]ManifestApp{}
	for _, a := range apps {
		byName[a.Name] = a
	}

	editor, ok := byName["Editor"]
	if !ok {
		t.Fatalf("Editor not detected; got %+v", apps)
	}
	if editor.Path != "Applications/Editor" {
		t.Errorf("Editor path = %q", editor.Path)
	}
	if editor.Exe != "editor.exe" {
		t.Errorf("Editor exe = %q, want editor.exe", editor.Exe)
	}
	if !editor.ProgramFiles {
		t.Error("Editor should be marked program_files (its C:\\Program Files link points at it)")
	}

	loose, ok := byName["Loose"]
	if !ok {
		t.Fatalf("Loose not detected; got %+v", apps)
	}
	// two candidate exes and no exact name match: fall back to <name>.exe
	if loose.Exe != "Loose.exe" {
		t.Errorf("Loose exe = %q, want Loose.exe", loose.Exe)
	}
	if loose.ProgramFiles {
		t.Error("Loose has no Program Files link, so program_files must be false")
	}
}

func TestDetectAppsFromComposeLock(t *testing.T) {
	cfh := NewCellarFH(testutil.NewPool(t))
	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)

	testutil.WriteFile(t, filepath.Join(cfh.Applications, "FromLock/tool.exe"), "MZ")
	testutil.WriteFile(t, filepath.Join(prefix, ".compose.lock"), "apps=FromLock\n")

	apps := DetectApps(cfh, prefix)
	if len(apps) != 1 || apps[0].Name != "FromLock" {
		t.Fatalf("got %+v, want FromLock from .compose.lock", apps)
	}
	if apps[0].Path != "Applications/FromLock" {
		t.Errorf("path = %q", apps[0].Path)
	}
	if apps[0].Exe != "tool.exe" {
		t.Errorf("exe = %q, want the single exe in the dir", apps[0].Exe)
	}
}

func TestDetectAppsIgnoresForeignSymlinks(t *testing.T) {
	cfh := NewCellarFH(testutil.NewPool(t))
	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)

	outside := filepath.Join(t.TempDir(), "Somewhere")
	testutil.WriteFile(t, filepath.Join(outside, "x.exe"), "MZ")
	testutil.SymlinkOrSkip(t, outside, filepath.Join(prefix, "drive_c/Somewhere"))

	if apps := DetectApps(cfh, prefix); len(apps) != 0 {
		t.Fatalf("a symlink pointing outside Applications was treated as an app: %+v", apps)
	}
}

func TestDetectAppDataScopes(t *testing.T) {
	cfh := NewCellarFH(testutil.NewPool(t))
	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)

	userDir := filepath.Join(prefix, "drive_c/users/tester")
	internal := filepath.Join(cfh.SupportApplications, "Internal/Editor")
	private := filepath.Join(cfh.SupportApplications, "Private/Editor")
	public := filepath.Join(cfh.SupportApplications, "Public/Editor")
	for _, d := range []string{internal, private, public} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testutil.SymlinkOrSkip(t, internal, filepath.Join(userDir, "AppData/Local/Editor"))
	testutil.SymlinkOrSkip(t, private, filepath.Join(userDir, "AppData/Roaming/Editor"))
	testutil.SymlinkOrSkip(t, public, filepath.Join(prefix, "drive_c/ProgramData/Editor"))

	got := DetectAppData(cfh, prefix)
	if len(got) != 1 {
		t.Fatalf("expected one merged entry, got %+v", got)
	}
	want := ManifestAppData{
		App:         "Editor",
		Local:       "Internal/Editor",
		Roaming:     "Private/Editor",
		ProgramData: "Public/Editor",
	}
	if got[0] != want {
		t.Fatalf("got %+v, want %+v", got[0], want)
	}
}

func TestDetectDLLComponentAndFonts(t *testing.T) {
	cfh := NewCellarFH(testutil.NewPool(t))

	prefix := filepath.Join(cfh.Prefixes, "p")
	testutil.MakePrefix(t, prefix)

	vcDir := filepath.Join(cfh.System, "Visual CXX", "v143", "x64")
	testutil.WriteFile(t, filepath.Join(vcDir, "msvcp140.dll"), "MZ")
	testutil.SymlinkOrSkip(t, filepath.Join(vcDir, "msvcp140.dll"),
		filepath.Join(prefix, "drive_c/windows/system32/msvcp140.dll"))

	if got, want := DetectDLLComponent(cfh, prefix, "Visual CXX", "msvcp140.dll"), "System/Visual CXX/v143"; got != want {
		t.Errorf("DetectDLLComponent = %q, want %q", got, want)
	}
	// a missing DLL is not an error, just empty
	if got := DetectDLLComponent(cfh, prefix, "Visual CXX", "nope.dll"); got != "" {
		t.Errorf("missing DLL returned %q", got)
	}

	fontSet := filepath.Join(cfh.System, "Fonts", "Core", "truetype")
	testutil.WriteFile(t, filepath.Join(fontSet, "arial.ttf"), "ttf")
	testutil.SymlinkOrSkip(t, filepath.Join(fontSet, "arial.ttf"),
		filepath.Join(prefix, "drive_c/windows/Fonts/arial.ttf"))

	fonts := DetectFonts(cfh, prefix)
	if len(fonts) != 1 || fonts[0] != "System/Fonts/Core" {
		t.Errorf("DetectFonts = %v, want [System/Fonts/Core]", fonts)
	}
}

func TestInferExe(t *testing.T) {
	dir := t.TempDir()

	// exact, case-insensitive match wins over other exes
	testutil.WriteFile(t, filepath.Join(dir, "App.EXE"), "MZ")
	testutil.WriteFile(t, filepath.Join(dir, "other.exe"), "MZ")
	if got := inferExe(dir, "App"); got != "App.EXE" {
		t.Errorf("exact match: got %q", got)
	}

	// single exe is used
	one := t.TempDir()
	testutil.WriteFile(t, filepath.Join(one, "run.exe"), "MZ")
	if got := inferExe(one, "Whatever"); got != "run.exe" {
		t.Errorf("single exe: got %q", got)
	}

	// ambiguous or empty: synthesise <app>.exe
	testutil.WriteFile(t, filepath.Join(dir, "a.exe"), "MZ")
	if got := inferExe(dir, "Third"); got != "Third.exe" {
		t.Errorf("ambiguous: got %q", got)
	}
	if got := inferExe(filepath.Join(dir, "missing"), "Gone"); got != "Gone.exe" {
		t.Errorf("missing dir: got %q", got)
	}
}

package migrate

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"Cellar/internal/testutil"
)

// fakeRunner writes the two places the extractors look for shipped payloads.
func fakeRunner(t *testing.T, root string, dlls []string, fonts []string) string {
	t.Helper()
	runnerDir := filepath.Join(root, "System", "Wine", "11.18")
	for _, dll := range dlls {
		testutil.WriteFile(t, filepath.Join(runnerDir, "lib/wine/x86_64-windows", dll), "builtin")
		testutil.WriteFile(t, filepath.Join(runnerDir, "lib/wine/i386-windows", dll), "builtin")
	}
	for _, font := range fonts {
		testutil.WriteFile(t, filepath.Join(runnerDir, "share/wine/fonts", font), "builtin font")
	}
	return runnerDir
}

// stubPE is what wineboot writes for a builtin: a fake PE with a marker in the
// header, which is how the extractors tell Wine's placeholders from native code.
const stubPE = "MZ\x00\x00Wine builtin DLL\x00\x00"

func TestLibrariesTakesNativeDLLsAndLeavesWinesAlone(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)
	runnerDir := fakeRunner(t, cfh.Root, []string{"kernel32.dll", "d3d11.dll"}, nil)

	win64 := filepath.Join(prefix, "drive_c/windows/system32")
	win32 := filepath.Join(prefix, "drive_c/windows/syswow64")
	// Wine's own placeholder for a DLL the runner ships.
	testutil.WriteFile(t, filepath.Join(win64, "kernel32.dll"), stubPE)
	// A native DLL an installer dropped: no marker, not in the runner.
	testutil.WriteFile(t, filepath.Join(win64, "avcodec-61.dll"), "native code")
	// A DXVK drop-in: flagged for the manifest instead of being duplicated.
	testutil.WriteFile(t, filepath.Join(win64, "d3d11.dll"), "native code, built by dxvk 2.4")
	// A 32-bit native DLL.
	testutil.WriteFile(t, filepath.Join(win32, "mfc42.dll"), "native code")

	res, err := Libraries(cfh, LibrariesOptions{PrefixName: "pet", PrefixDir: prefix, RunnerDir: runnerDir})
	if err != nil {
		t.Fatalf("Libraries: %v", err)
	}

	if len(res.Moved) != 2 {
		t.Fatalf("moved = %+v, want avcodec-61.dll and mfc42.dll", res.Moved)
	}
	if res.SkippedBuiltin != 1 {
		t.Errorf("SkippedBuiltin = %d, want 1 (kernel32.dll)", res.SkippedBuiltin)
	}
	if !res.DetectedDXVK {
		t.Error("the DXVK drop-in was not detected")
	}

	for _, name := range []string{"avcodec-61.dll", "mfc42.dll"} {
		arch := "system32"
		if name == "mfc42.dll" {
			arch = "syswow64"
		}
		target := filepath.Join(cfh.LibrariesDir("pet"), arch, name)
		if got := testutil.ReadFile(t, target); got != "native code" {
			t.Errorf("%s in the pool = %q", name, got)
		}
		if link, err := os.Readlink(filepath.Join(prefix, "drive_c/windows", arch, name)); err != nil {
			t.Errorf("%s is not a symlink: %v", name, err)
		} else if link != target {
			t.Errorf("%s -> %q", name, link)
		}
	}

	// Wine's placeholder is still a real file, untouched.
	info, err := os.Lstat(filepath.Join(win64, "kernel32.dll"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Error("a Wine placeholder was moved")
	}
	// The DXVK drop-in stays put: the manifest describes it, the pool does not copy it.
	if info, err := os.Lstat(filepath.Join(win64, "d3d11.dll")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Error("the DXVK drop-in was moved instead of flagged")
	}

	// compose puts them back.
	for _, name := range []string{"system32/avcodec-61.dll", "syswow64/mfc42.dll"} {
		if err := os.Remove(filepath.Join(prefix, "drive_c/windows", name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := LinkLibraries(cfh, "pet", prefix, false); err != nil {
		t.Fatalf("LinkLibraries: %v", err)
	}
	for _, name := range []string{"system32/avcodec-61.dll", "syswow64/mfc42.dll"} {
		if _, err := os.Readlink(filepath.Join(prefix, "drive_c/windows", name)); err != nil {
			t.Errorf("%s not relinked: %v", name, err)
		}
	}
}

func TestFontsExtractsInstalledFontsAndDeduplicates(t *testing.T) {
	cfh := mustPool(t)
	runnerDir := fakeRunner(t, cfh.Root, nil, []string{"tahoma.ttf"})

	fontsOf := func(prefix string, files map[string]string) {
		t.Helper()
		makeSkeleton(t, prefix)
		for name, body := range files {
			testutil.WriteFile(t, filepath.Join(prefix, "drive_c/windows/Fonts", name), body)
		}
	}

	first := filepath.Join(cfh.Prefixes, "one")
	fontsOf(first, map[string]string{
		"tahoma.ttf": "builtin font",      // the runner ships this name
		"myfont.ttf": "custom font bytes", // an installed font
		"notes.txt":  "not a font",
	})
	res, err := Fonts(cfh, FontsOptions{PrefixDir: first, RunnerDir: runnerDir})
	if err != nil {
		t.Fatalf("Fonts: %v", err)
	}
	if len(res.Moved) != 1 || res.Moved[0] != "myfont.ttf" {
		t.Fatalf("moved = %v, want myfont.ttf only", res.Moved)
	}
	if res.SkippedBuiltin != 1 {
		t.Errorf("SkippedBuiltin = %d, want 1", res.SkippedBuiltin)
	}
	if got := testutil.ReadFile(t, filepath.Join(cfh.SupportFonts, "myfont.ttf")); got != "custom font bytes" {
		t.Errorf("font in the pool = %q", got)
	}
	if _, err := os.Readlink(filepath.Join(first, "drive_c/windows/Fonts/myfont.ttf")); err != nil {
		t.Errorf("font is not a symlink: %v", err)
	}

	// The same font in another prefix is the same bytes: dedupe, do not duplicate.
	second := filepath.Join(cfh.Prefixes, "two")
	fontsOf(second, map[string]string{"myfont.ttf": "custom font bytes"})
	res, err = Fonts(cfh, FontsOptions{PrefixDir: second, RunnerDir: runnerDir})
	if err != nil {
		t.Fatalf("Fonts (second): %v", err)
	}
	if len(res.Deduplicated) != 1 || res.Deduplicated[0] != "myfont.ttf" {
		t.Errorf("deduplicated = %v, want myfont.ttf", res.Deduplicated)
	}
	if len(res.Moved) != 0 {
		t.Errorf("a duplicate was moved again: %v", res.Moved)
	}

	// A different font with the same name is a collision, not a duplicate: it must
	// not overwrite the shared copy.
	third := filepath.Join(cfh.Prefixes, "three")
	fontsOf(third, map[string]string{"myfont.ttf": "different bytes"})
	res, err = Fonts(cfh, FontsOptions{PrefixDir: third, RunnerDir: runnerDir})
	if err != nil {
		t.Fatalf("Fonts (third): %v", err)
	}
	if len(res.Moved) != 1 {
		t.Fatalf("moved = %v, want the colliding font under its own name", res.Moved)
	}
	if got := testutil.ReadFile(t, filepath.Join(cfh.SupportFonts, "myfont.ttf")); got != "custom font bytes" {
		t.Errorf("the shared font was overwritten: %q", got)
	}
	if _, err := os.Stat(filepath.Join(cfh.SupportFonts, "myfont_three.ttf")); err != nil {
		t.Errorf("the colliding font was not stored separately: %v", err)
	}

	// compose links them back into any prefix.
	if err := LinkFonts(cfh, third, false); err != nil {
		t.Fatalf("LinkFonts: %v", err)
	}
	if _, err := os.Readlink(filepath.Join(third, "drive_c/windows/Fonts/myfont.ttf")); err != nil {
		t.Errorf("font not relinked: %v", err)
	}
}

func TestDOSMapsRecordsCustomLettersOnly(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "pet")
	makeSkeleton(t, prefix)
	hostDir := filepath.Join(t.TempDir(), "games")

	dosDir := filepath.Join(prefix, "dosdevices")
	if err := os.Symlink(hostDir, filepath.Join(dosDir, "e:")); err != nil {
		t.Fatal(err)
	}
	// Wine's own mappings and a link back into the prefix are not discoveries.
	if err := os.Symlink("/", filepath.Join(dosDir, "z:")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(prefix, "drive_c"), filepath.Join(dosDir, "g:")); err != nil {
		t.Fatal(err)
	}

	res, err := DOSMaps(DOSMapsOptions{PrefixDir: prefix})
	if err != nil {
		t.Fatalf("DOSMaps: %v", err)
	}
	got := res.ToManifestMap()
	if len(got) != 1 || got["e"] != hostDir {
		t.Fatalf("recorded %v, want e -> %s", got, hostDir)
	}

	// And compose recreates the letter from the manifest.
	if err := os.Remove(filepath.Join(dosDir, "e:")); err != nil {
		t.Fatal(err)
	}
	if err := ApplyDOSMaps(prefix, got, false); err != nil {
		t.Fatalf("ApplyDOSMaps: %v", err)
	}
	target, err := os.Readlink(filepath.Join(dosDir, "e:"))
	if err != nil {
		t.Fatalf("e: was not recreated: %v", err)
	}
	if target != hostDir {
		t.Errorf("e: -> %q", target)
	}
}

// A letter the caller generates itself is not a discovery: adopt passes the app and
// unix drives so they do not get written into [dosdevices] as if an installer made
// them.
func TestDOSMapsIgnoresGeneratedLetters(t *testing.T) {
	prefix := filepath.Join(t.TempDir(), "p")
	makeSkeleton(t, prefix)
	for _, name := range []string{"d:", "x:"} {
		if err := os.Symlink(t.TempDir(), filepath.Join(prefix, "dosdevices", name)); err != nil {
			t.Fatal(err)
		}
	}

	res, err := DOSMaps(DOSMapsOptions{PrefixDir: prefix, Ignore: []string{"d", "x"}})
	if err != nil {
		t.Fatalf("DOSMaps: %v", err)
	}
	if len(res.Entries) != 0 {
		t.Errorf("recorded %v, want nothing: both letters are generated by compose", res.Entries)
	}
}

// wineVersionOf records which runtime produced a core. It shells out, so it gets a
// stand-in script: the point is that a missing or broken runner writes nothing and
// says nothing rather than failing a capture.
func TestWineVersionOf(t *testing.T) {
	cfh := mustPool(t)
	base := filepath.Join(cfh.Root, "System/Wine/11.18/bin")
	testutil.WriteFile(t, filepath.Join(base, "wine"), "#!/bin/sh\necho 'wine-11.18 (Staging)'\n")
	if err := os.Chmod(filepath.Join(base, "wine"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := wineVersionOf(cfh, "System/Wine/11.18"); got != "wine-11.18 (Staging)" {
		t.Errorf("version = %q", got)
	}
	if got := wineVersionOf(cfh, ""); got != "" {
		t.Errorf("a manifest with no runner gave %q, want empty", got)
	}
	if got := wineVersionOf(cfh, "System/Wine/missing"); got != "" {
		t.Errorf("a missing runner gave %q, want empty", got)
	}
}

func TestIsCrossDevice(t *testing.T) {
	if isCrossDevice(nil) {
		t.Error("nil is not a cross-device error")
	}
	exdev := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EXDEV}
	if !isCrossDevice(exdev) {
		t.Error("EXDEV was not recognised; a rename across filesystems would fail instead of copying")
	}
	other := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EACCES}
	if isCrossDevice(other) {
		t.Error("a permission error was treated as cross-device")
	}
}

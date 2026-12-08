package migrate_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"
	"Cellar/internal/migrate"

	"Cellar/internal/testutil"
)

// These tests target the code the binary actually calls (migrate.Import,
// migrate.AppData, migrate.Prefix). The near-identical implementations in
// package internal are exercised by internal/*_test.go; if they are ever
// deleted, those tests should go with them.

func TestImportWritesUsableManifest(t *testing.T) {
	cfh := mustPool(t)
	if err := os.MkdirAll(filepath.Join(cfh.System, "Wine", "11.18"), 0o755); err != nil {
		t.Fatal(err)
	}

	// an external prefix with one app linked out to the pool
	src := filepath.Join(t.TempDir(), "legacy")
	testutil.MakePrefix(t, src)
	if err := os.MkdirAll(filepath.Join(cfh.Applications, "Editor"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfh.Applications, "Editor", "editor.exe"), "MZ")
	testutil.SymlinkOrSkip(t, filepath.Join(cfh.Applications, "Editor"), filepath.Join(src, "drive_c/Program Files/Editor"))

	if err := migrate.Import(cfh, migrate.ImportOptions{SourcePrefix: src, Mode: "keep"}); err != nil {
		t.Fatalf("Import: %v", err)
	}

	manifests, err := os.ReadDir(cfh.Manifests)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 1 || manifests[0].Name() != "legacy.toml" {
		t.Fatalf("expected legacy.toml, got %v", manifests)
	}

	m, err := internal.LoadManifest(filepath.Join(cfh.Manifests, "legacy.toml"))
	if err != nil {
		t.Fatalf("the manifest it wrote does not load: %v", err)
	}
	if m.Runner != "System/Wine/11.18" {
		t.Errorf("runner = %q, want the newest runtime", m.Runner)
	}
	if m.Arch != "win64" {
		t.Errorf("arch = %q", m.Arch)
	}
	if len(m.Apps) != 1 || m.Apps[0].Name != "Editor" {
		t.Fatalf("apps = %+v, want the detected Editor", m.Apps)
	}
	if m.Apps[0].Parent != "Program Files" {
		t.Errorf("Editor parent = %q, want Program Files", m.Apps[0].Parent)
	}
	if _, err := os.Stat(filepath.Join(cfh.Prefixes, "legacy")); err != nil {
		t.Errorf("prefix was not relocated into the pool: %v", err)
	}
}

func TestImportRefusesQuietlyDestructiveCases(t *testing.T) {
	cfh := mustPool(t)
	src := filepath.Join(t.TempDir(), "legacy")
	testutil.MakePrefix(t, src)

	// existing manifest without --force
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "legacy.toml"), "runner = \"r\"\n")
	if err := migrate.Import(cfh, migrate.ImportOptions{SourcePrefix: src, Mode: "keep"}); err == nil {
		t.Error("existing manifest was overwritten without --force")
	}
	if err := migrate.Import(cfh, migrate.ImportOptions{SourcePrefix: src, Mode: "keep", Force: true}); err != nil {
		t.Errorf("--force did not overwrite: %v", err)
	}

	// not a prefix
	if err := migrate.Import(cfh, migrate.ImportOptions{SourcePrefix: t.TempDir(), Mode: "keep"}); err == nil {
		t.Error("a non-prefix source was accepted")
	}

	// bad name
	if err := migrate.Import(cfh, migrate.ImportOptions{SourcePrefix: src, Mode: "keep", Name: "../escape", Force: true}); err == nil {
		t.Error("path traversal in --name was accepted")
	}

	// pool prefix under a different name without --keep
	inPool := filepath.Join(cfh.Prefixes, "stays")
	testutil.MakePrefix(t, inPool)
	if err := migrate.Import(cfh, migrate.ImportOptions{SourcePrefix: inPool, Mode: "link", Name: "renamed"}); err == nil {
		t.Error("renaming a pool prefix without keep was accepted")
	}
}

func TestAppDataApplyMovesAndUpdatesManifest(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	userDir := filepath.Join(prefix, "drive_c/users/tester")
	testutil.WriteFile(t, filepath.Join(userDir, "AppData/Local/TestApp/data.bin"), "local")

	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	m.WineUser = "tester"
	manifestPath := filepath.Join(cfh.Manifests, "demo.toml")
	if err := m.Save(manifestPath); err != nil {
		t.Fatal(err)
	}

	opts := migrate.AppDataOptions{PrefixArg: "demo", Apply: true, Only: []string{"TestApp"}}
	if err := migrate.AppData(cfh, opts); err != nil {
		t.Fatalf("AppData: %v", err)
	}

	link := filepath.Join(userDir, "AppData/Local/TestApp")
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("Local/TestApp was not symlinked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfh.SupportApplications, "Internal/TestApp/data.bin")); err != nil {
		t.Fatalf("payload was not moved: %v", err)
	}

	back, err := internal.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("manifest no longer loads: %v", err)
	}
	if len(back.AppData) != 1 || back.AppData[0].Local != "Internal/TestApp" {
		t.Fatalf("manifest appdata = %+v", back.AppData)
	}
}

func TestAppDataRequiresSelectionToApply(t *testing.T) {
	cfh := mustPool(t)
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	err := migrate.AppData(cfh, migrate.AppDataOptions{PrefixArg: "demo", Apply: true})
	if err == nil || !strings.Contains(err.Error(), "--all or --only") {
		t.Fatalf("got %v, want a --all/--only error", err)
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

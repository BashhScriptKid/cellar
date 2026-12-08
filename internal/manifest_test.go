package internal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal/testutil"
)

func TestLoadManifestAppliesDefaults(t *testing.T) {
	cfh := mustPool(t)
	path := filepath.Join(cfh.Manifests, "plain.toml")
	testutil.WriteFile(t, path, `runner = "System/Wine/11.18-staging-wow64"
`)

	m, err := LoadManifest(path)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.Arch != "win64" {
		t.Errorf("arch = %q, want win64", m.Arch)
	}
	if m.AppDrive != "d" || m.UnixDrive != "x" {
		t.Errorf("drive defaults = %q/%q, want d/x", m.AppDrive, m.UnixDrive)
	}
	if m.HomeBind != "/Windows/User" {
		t.Errorf("home_bind = %q, want /Windows/User", m.HomeBind)
	}
	// Prefix stays empty here; it is filled from the filename by LoadManifestByArg
	if m.Prefix != "" {
		t.Errorf("prefix should stay unset, got %q", m.Prefix)
	}
}

func TestLoadManifestRejectsUnknownKeys(t *testing.T) {
	cfh := mustPool(t)
	cases := map[string]string{
		"top level typo": `runner = "r"
runnr = "oops"
`,
		"nested typo": `runner = "r"

[[apps]]
name = "X"
path = "Applications/X"
exe = "x.exe"
oops = 1
`,
	}
	for name, content := range cases {
		path := filepath.Join(cfh.Manifests, "bad.toml")
		testutil.WriteFile(t, path, content)
		if _, err := LoadManifest(path); err == nil {
			t.Errorf("%s: expected unknown-key error, got none", name)
		} else if !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("%s: error does not mention unknown keys: %v", name, err)
		}
	}
}

func TestLoadManifestByArgFallsBackToFilename(t *testing.T) {
	cfh := mustPool(t)
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "named.toml"), "runner = \"r\"\n")

	m, err := LoadManifestByArg(cfh, "named")
	if err != nil {
		t.Fatalf("LoadManifestByArg: %v", err)
	}
	if m.Prefix != "named" {
		t.Errorf("prefix = %q, want the manifest name", m.Prefix)
	}

	// an explicit prefix wins over the filename
	testutil.WriteFile(t, filepath.Join(cfh.Manifests, "other.toml"), "runner = \"r\"\nprefix = \"explicit\"\n")
	m, err = LoadManifestByArg(cfh, "other")
	if err != nil {
		t.Fatalf("LoadManifestByArg: %v", err)
	}
	if m.Prefix != "explicit" {
		t.Errorf("prefix = %q, want explicit", m.Prefix)
	}
}

func TestResolveManifestPath(t *testing.T) {
	cfh := mustPool(t)
	abs := filepath.Join(cfh.Manifests, "by-name.toml")
	testutil.WriteFile(t, abs, "runner = \"r\"\n")

	cases := []struct {
		name    string
		arg     string
		want    string
		wantErr bool
	}{
		{"by name", "by-name", abs, false},
		{"by path", abs, abs, false},
		{"missing name", "nope", "", true},
		{"missing path", filepath.Join(cfh.Manifests, "nope.toml"), "", true},
	}
	for _, c := range cases {
		got, err := ResolveManifestPath(cfh, c.arg)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", c.name, err, c.wantErr)
			continue
		}
		if !c.wantErr && got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestManifestSaveIsAtomicAndRoundTrips(t *testing.T) {
	cfh := mustPool(t)
	m := NewManifest(cfh, "saved", "System/Wine/11.18-staging-wow64")
	m.Apps = []ManifestApp{{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe", ProgramFiles: true}}
	m.AppData = []ManifestAppData{{App: "Editor", Local: "Internal/Editor"}}

	path := filepath.Join(cfh.Manifests, "saved.toml")
	if err := m.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// no temp files left behind in the manifest dir
	entries, err := os.ReadDir(cfh.Manifests)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".manifest-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want 0644", info.Mode().Perm())
	}

	back, err := LoadManifest(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(back.Apps) != 1 || back.Apps[0].Name != "Editor" || back.Apps[0].Parent != "Program Files" {
		t.Errorf("apps did not round-trip: %+v", back.Apps)
	}
	if len(back.AppData) != 1 || back.AppData[0].Local != "Internal/Editor" {
		t.Errorf("appdata did not round-trip: %+v", back.AppData)
	}
	if back.Bridges["media"] != "/media" {
		t.Errorf("bridges did not round-trip: %+v", back.Bridges)
	}
}

func TestManifestSaveCreatesDirectory(t *testing.T) {
	cfh := mustPool(t)
	m := NewManifest(cfh, "deep", "r")
	path := filepath.Join(cfh.Manifests, "nested", "deep.toml")
	if err := m.Save(path); err != nil {
		t.Fatalf("Save into a new directory: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
}

func TestNewManifestDefaults(t *testing.T) {
	cfh := mustPool(t)
	m := NewManifest(cfh, "demo", "System/Wine/x")
	if m.Prefix != "demo" || m.Runner != "System/Wine/x" {
		t.Errorf("name/runner = %q/%q", m.Prefix, m.Runner)
	}
	if m.Arch != "win64" || m.AppDrive != "d" || m.UnixDrive != "x" {
		t.Errorf("defaults = arch %q drives %q/%q", m.Arch, m.AppDrive, m.UnixDrive)
	}
	if m.HomeBind != cfh.User {
		t.Errorf("home_bind = %q, want the pool User dir (%q)", m.HomeBind, cfh.User)
	}
	if m.Bridges["media"] != "/media" || m.Bridges["mnt"] != "/mnt" {
		t.Errorf("bridges = %+v", m.Bridges)
	}
}

// A mount alias becomes a path inside the pool; a drive letter may only point at
// pool paths, so a host path has to be declared as a mount first.
func TestManifestValidatesMountsAndDOSDevices(t *testing.T) {
	good := Manifest{
		Runner:    "System/Wine/x",
		AppDrive:  "d",
		UnixDrive: "x",
		Mounts:    map[string]string{"games": "/mnt/games"},
		DOSDevices: map[string]string{
			"e": "Support/Prefixes/Mounts/p/e",
		},
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}

	cases := map[string]Manifest{
		"relative mount": {
			Runner: "r", AppDrive: "d", UnixDrive: "x",
			Mounts: map[string]string{"games": "mnt/games"},
		},
		"bad mount alias": {
			Runner: "r", AppDrive: "d", UnixDrive: "x",
			Mounts: map[string]string{"../etc": "/etc"},
		},
		"host path as a drive": {
			Runner: "r", AppDrive: "d", UnixDrive: "x",
			DOSDevices: map[string]string{"e": "/mnt/games"},
		},
		"wine drive letter": {
			Runner: "r", AppDrive: "d", UnixDrive: "x",
			DOSDevices: map[string]string{"c": "Support/x"},
		},
		"collides with app_drive": {
			Runner: "r", AppDrive: "d", UnixDrive: "x",
			DOSDevices: map[string]string{"d": "Support/x"},
		},
		"escapes the pool": {
			Runner: "r", AppDrive: "d", UnixDrive: "x",
			DOSDevices: map[string]string{"e": "../outside"},
		},
		"not a drive": {
			Runner: "r", AppDrive: "d", UnixDrive: "x",
			DOSDevices: map[string]string{"wibble": "Support/x"},
		},
	}
	for name, m := range cases {
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted, want an error", name)
		}
	}
}

// Every AppData target must stay inside Support/Applications, and an app name
// must be usable as one path component.
func TestManifestValidatesAppDataPaths(t *testing.T) {
	good := Manifest{
		Runner: "r", AppDrive: "d", UnixDrive: "x",
		AppData: []ManifestAppData{{App: "Game", LocalLow: "Protected/Game", Local: "Internal/Game"}},
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	for name, entry := range map[string]ManifestAppData{
		"absolute": {App: "Game", Local: "/etc"},
		"climbing": {App: "Game", Roaming: "../outside"},
		"unclean":  {App: "Game", ProgramData: "Public/../../etc"},
		"no app":   {Local: "Internal/x"},
		"slash":    {App: "a/b", Local: "Internal/x"},
		"dotdot":   {App: "..", Local: "Internal/x"},
	} {
		m := Manifest{Runner: "r", AppDrive: "d", UnixDrive: "x", AppData: []ManifestAppData{entry}}
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted, want an error", name)
		}
	}
}

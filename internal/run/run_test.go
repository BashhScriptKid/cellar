package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
)

func TestResolveRunTarget(t *testing.T) {
	base := internal.Manifest{
		AppDrive: "d",
		Apps: []internal.ManifestApp{
			{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe", ProgramFiles: true},
			{Name: "Loose", Path: "Applications/Loose", Exe: "loose.exe"},
		},
	}

	cases := []struct {
		name     string
		m        internal.Manifest
		appArg   string
		wantPath string
		wantKey  string
		wantErr  bool
	}{
		{
			name:     "explicit unix path",
			m:        base,
			appArg:   "/usr/bin/thing",
			wantPath: "/usr/bin/thing",
			wantKey:  "thing",
		},
		{
			name:     "explicit windows path",
			m:        base,
			appArg:   `C:\apps\Tool.exe`,
			wantPath: `C:\apps\Tool.exe`,
			wantKey:  "Tool",
		},
		{
			name:     "program files app",
			m:        base,
			appArg:   "Editor",
			wantPath: `C:\Program Files\Editor\editor.exe`,
			wantKey:  "Editor",
		},
		{
			name:     "drive-mapped app strips the pool prefix",
			m:        base,
			appArg:   "Loose",
			wantPath: `D:\Loose\loose.exe`,
			wantKey:  "Loose",
		},
		{
			name:     "empty app means the first one",
			m:        base,
			appArg:   "",
			wantPath: `C:\Program Files\Editor\editor.exe`,
			wantKey:  "Editor",
		},
		{
			name:     "missing app_drive falls back to D",
			m:        internal.Manifest{Apps: []internal.ManifestApp{{Name: "X", Path: "Applications/X", Exe: "x.exe"}}},
			appArg:   "X",
			wantPath: `D:\X\x.exe`,
			wantKey:  "X",
		},
		{
			name:    "unknown app is an error that lists what exists",
			m:       base,
			appArg:  "Nope",
			wantErr: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, key, err := resolveRunTarget(c.m, c.appArg)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %q", path)
				}
				if !strings.Contains(err.Error(), "Editor") {
					t.Errorf("error should list the known apps: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveRunTarget: %v", err)
			}
			if path != c.wantPath {
				t.Errorf("winPath = %q, want %q", path, c.wantPath)
			}
			if key != c.wantKey {
				t.Errorf("sessionKey = %q, want %q", key, c.wantKey)
			}
		})
	}
}

func TestResolveRunTargetSanitisesSessionKey(t *testing.T) {
	// session keys end up as directory names, so anything outside the safe set
	// must be folded to underscores
	m := internal.Manifest{Apps: []internal.ManifestApp{{Name: "My App (beta)!", Path: "Applications/X", Exe: "x.exe"}}}
	_, key, err := resolveRunTarget(m, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(key, " ()!") {
		t.Errorf("session key %q still contains unsafe characters", key)
	}
	if key != "My_App__beta__" {
		t.Errorf("session key = %q", key)
	}
}

func TestBuildDLLOverrides(t *testing.T) {
	t.Run("env wins", func(t *testing.T) {
		t.Setenv("WINEDLLOVERRIDES", "foo=n")
		if got := buildDLLOverrides(internal.Manifest{DXVK: "x", VCXX: "y"}); got != "foo=n" {
			t.Errorf("got %q, want the environment value untouched", got)
		}
	})

	t.Run("nothing declared", func(t *testing.T) {
		t.Setenv("WINEDLLOVERRIDES", "")
		if got := buildDLLOverrides(internal.Manifest{}); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})

	t.Run("components combine", func(t *testing.T) {
		t.Setenv("WINEDLLOVERRIDES", "")
		got := buildDLLOverrides(internal.Manifest{DXVK: "System/DXVK/2", VKD3D: "System/VKD3D/1", VCXX: "System/Visual CXX"})
		for _, want := range []string{"d3d9=n;", "d3d10core=n;", "d3d11=n;", "dxgi=n;", "d3d12=n;", "msvcp140=n;", "vcruntime140=n;", "concrt140=n;"} {
			if !strings.Contains(got, want) {
				t.Errorf("overrides %q missing %q", got, want)
			}
		}
	})
}

func TestBuildBwrapArgs(t *testing.T) {
	cfh := mustPool(t)
	m := internal.NewManifest(cfh, "demo", "System/Wine/x")
	m.Bridges = map[string]string{"media": "/media", "mnt": "/mnt"}

	args, err := buildBwrapArgs(cfh, m, "/pool/Prefixes/demo", "/pool/Prefixes/demo", "/pool/System/Wine/x/bin/wine", "/pool/System/Wine/x/bin/wineserver", `C:\Program Files\Demo\demo.exe`, nil, true)
	if err != nil {
		t.Fatalf("buildBwrapArgs: %v", err)
	}

	joined := strings.Join(args, " ")
	for _, want := range []string{
		"bwrap",
		"--unshare-user",
		"--die-with-parent",
		"--ro-bind / /",
		"--tmpfs /home",
		"--bind " + cfh.Applications + " " + cfh.Applications,
		"--setenv WINEPREFIX /pool/Prefixes/demo",
		"--setenv HOME /Windows/User",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("bwrap args missing %q:\n%s", want, joined)
		}
	}

	// bridges are mounted in a deterministic (sorted) order
	mediaIdx := strings.Index(joined, "/media")
	mntIdx := strings.Index(joined, "/mnt")
	if mediaIdx < 0 || mntIdx < 0 {
		t.Fatalf("bridges missing from args:\n%s", joined)
	}
	if mediaIdx > mntIdx {
		t.Errorf("bridges are not sorted: media at %d, mnt at %d", mediaIdx, mntIdx)
	}

	// the flusher runs the app and then waits for wineserver
	if !strings.HasSuffix(strings.TrimSpace(joined), `C:\Program Files\Demo\demo.exe`) {
		t.Errorf("launch target is not the last argument:\n%s", joined)
	}

	// a dry run must not create bridge mountpoints on the host
	if _, err := os.Stat(filepath.Join(cfh.Root, "Unix", "media")); !os.IsNotExist(err) {
		t.Error("dry run created a bridge mountpoint")
	}
}

func TestCopyFileIfMissingKeepsExisting(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(base, "dst")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := copyFileIfMissing(src, dst); err != nil {
		t.Fatalf("copyFileIfMissing: %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "old" {
		t.Errorf("copyFileIfMissing clobbered the destination: %q", got)
	}

	fresh := filepath.Join(base, "fresh")
	if err := copyFileIfMissing(src, fresh); err != nil {
		t.Fatalf("copyFileIfMissing into a new path: %v", err)
	}
	if got, _ := os.ReadFile(fresh); string(got) != "new" {
		t.Errorf("copyFileIfMissing wrote %q", got)
	}
}

func TestExitErrorMessage(t *testing.T) {
	err := ExitError{Code: 111}
	if !strings.Contains(err.Error(), "111") {
		t.Errorf("ExitError message = %q", err.Error())
	}
}

func TestRunRejectsBadSessionRAM(t *testing.T) {
	cfh := mustPool(t)
	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfh.Prefixes, "demo", "drive_c"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(cfh.Prefixes, "demo", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("system.reg", "WINE REGISTRY Version 2\n")
	write("user.reg", "WINE REGISTRY Version 2\n")

	// a stub runner so the executable check passes and the RAM check is reached
	bin := filepath.Join(cfh.System, "Wine", "11.18", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wine", "wineserver"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("CELLAR_SESSION_RAM", "256M,suid")
	// an explicit Windows path skips manifest app lookup, so the run reaches
	// the session-RAM validation
	err := Run(cfh, Options{Name: "demo", App: `C:\demo.exe`, DryRun: true})
	if err == nil {
		t.Fatal("a mount-option injection in CELLAR_SESSION_RAM was accepted")
	}
	if !strings.Contains(err.Error(), "CELLAR_SESSION_RAM") {
		t.Fatalf("error does not name the variable: %v", err)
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

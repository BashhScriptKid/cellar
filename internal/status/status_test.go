package status

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
)

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
// rowFor returns the status table line for a prefix, if present.
func rowFor(out, name string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == name {
			return line, true
		}
	}
	return "", false
}

func TestStatusTableStates(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))

	// ok: manifest + valid prefix
	okPrefix := filepath.Join(cfh.Prefixes, "good")
	testutil.MakePrefix(t, okPrefix)
	good := internal.NewManifest(cfh, "good", "System/Wine/11.18")
	good.Apps = []internal.ManifestApp{{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe"}}
	good.AppData = []internal.ManifestAppData{{App: "Editor", Local: "Internal/Editor"}}
	if err := good.Save(filepath.Join(cfh.Manifests, "good.toml")); err != nil {
		t.Fatal(err)
	}

	// no-prefix: manifest only
	only := internal.NewManifest(cfh, "only", "System/Wine/11.18")
	if err := only.Save(filepath.Join(cfh.Manifests, "only.toml")); err != nil {
		t.Fatal(err)
	}

	// no-manifest: valid prefix, nothing declared
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "bare"))

	// incomplete: a directory that is not a prefix. AllPrefixNames skips these,
	// so it only shows up when asked for by name.
	if err := os.MkdirAll(filepath.Join(cfh.Prefixes, "half"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfh.Prefixes, "half", "system.reg"), "")

	var err error
	out := testutil.CaptureStdout(t, func() {
		err = Run(cfh, Options{})
	})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if !strings.Contains(out, "PREFIX") || !strings.Contains(out, "RUNNER") {
		t.Fatalf("no table header:\n%s", out)
	}

	// re-render including the explicit names, so the "incomplete" state is reachable
	out = testutil.CaptureStdout(t, func() {
		_ = Run(cfh, Options{Names: []string{"good", "only", "bare", "half"}, NoSizes: true})
	})

	cases := []struct {
		name        string
		wantState   string
		wantMode    string
		wantApps    string
		wantAppData string
	}{
		{"good", "ok", "wine", "1", "1"},
		{"only", "no-prefix", "wine", "0", "0"},
		{"bare", "no-manifest", "-", "0", "0"},
		{"half", "incomplete", "-", "0", "0"},
	}
	for _, c := range cases {
		line, ok := rowFor(out, c.name)
		if !ok {
			t.Errorf("%s: row missing from output:\n%s", c.name, out)
			continue
		}
		fields := strings.Fields(line)
		// name arch mode apps appdata [size] state runner
		if len(fields) < 7 {
			t.Errorf("%s: unexpected row shape %q", c.name, line)
			continue
		}
		if fields[2] != c.wantMode {
			t.Errorf("%s: mode = %q, want %q", c.name, fields[2], c.wantMode)
		}
		if fields[3] != c.wantApps {
			t.Errorf("%s: apps = %q, want %q", c.name, fields[3], c.wantApps)
		}
		if fields[4] != c.wantAppData {
			t.Errorf("%s: appdata = %q, want %q", c.name, fields[4], c.wantAppData)
		}
		if !strings.Contains(line, c.wantState) {
			t.Errorf("%s: state %q not in row %q", c.name, c.wantState, line)
		}
	}
}

func TestStatusNoSizes(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))
	m := internal.NewManifest(cfh, "demo", "System/Wine/x")
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	var err error
	out := testutil.CaptureStdout(t, func() { err = Run(cfh, Options{NoSizes: true}) })
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if strings.Contains(out, "Support") || strings.Contains(out, "pool usage") {
		t.Errorf("--no-sizes still printed pool usage:\n%s", out)
	}
}

func TestStatusAppsView(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))

	a := internal.NewManifest(cfh, "alpha", "r")
	a.Apps = []internal.ManifestApp{{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe"}}
	if err := a.Save(filepath.Join(cfh.Manifests, "alpha.toml")); err != nil {
		t.Fatal(err)
	}
	b := internal.NewManifest(cfh, "beta", "r")
	b.AppData = []internal.ManifestAppData{{App: "Editor", Local: "Internal/Editor"}}
	b.Apps = []internal.ManifestApp{{Name: "Zeta", Path: "Applications/Zeta", Exe: "zeta.exe"}}
	if err := b.Save(filepath.Join(cfh.Manifests, "beta.toml")); err != nil {
		t.Fatal(err)
	}

	var err error
	out := testutil.CaptureStdout(t, func() { err = Run(cfh, Options{AppsView: true}) })
	if err != nil {
		t.Fatalf("Status apps view: %v", err)
	}

	if !strings.Contains(out, "PROVIDED BY") {
		t.Fatalf("no apps header:\n%s", out)
	}
	editorLine, ok := rowFor(out, "Editor")
	if !ok {
		t.Fatalf("Editor missing:\n%s", out)
	}
	for _, want := range []string{"alpha(apps)", "beta(appdata)"} {
		if !strings.Contains(editorLine, want) {
			t.Errorf("Editor row %q missing %q", editorLine, want)
		}
	}
	// sorted by app name
	if strings.Index(out, "Editor") > strings.Index(out, "Zeta") {
		t.Errorf("apps are not sorted:\n%s", out)
	}
}

func TestStatusWarnsAboutUserDir(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	if err := os.RemoveAll(cfh.User); err != nil {
		t.Fatal(err)
	}

	var err error
	output := testutil.CaptureStderr(t, func() {
		_ = testutil.CaptureStdout(t, func() { err = Run(cfh, Options{NoSizes: true}) })
	})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !strings.Contains(output, "WARN") || !strings.Contains(output, cfh.User) {
		t.Errorf("missing User dir did not warn:\n%s", output)
	}
}

func TestStatusNameFilter(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	for _, name := range []string{"keep", "skip"} {
		testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, name))
		m := internal.NewManifest(cfh, name, "r")
		if err := m.Save(filepath.Join(cfh.Manifests, name+".toml")); err != nil {
			t.Fatal(err)
		}
	}

	var err error
	out := testutil.CaptureStdout(t, func() {
		err = Run(cfh, Options{Names: []string{"keep"}, NoSizes: true})
	})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if _, ok := rowFor(out, "keep"); !ok {
		t.Errorf("requested prefix missing:\n%s", out)
	}
	if _, ok := rowFor(out, "skip"); ok {
		t.Errorf("unrequested prefix still listed:\n%s", out)
	}
}

package status

import (
	"os"
	"path/filepath"
	"strconv"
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

func TestPorcelainPrefixes(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))
	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	m.Apps = []internal.ManifestApp{{Name: "Editor", Path: "Applications/Editor", Exe: "editor.exe"}}
	m.AppData = []internal.ManifestAppData{
		{App: "Editor", Local: "Internal/Editor"},
		{App: "Editor", Roaming: "Internal/EditorRoaming"},
	}
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	var out, errOut string
	errOut = testutil.CaptureStderr(t, func() {
		out = testutil.CaptureStdout(t, func() {
			if err := Run(cfh, Options{Porcelain: true}); err != nil {
				t.Fatalf("Run: %v", err)
			}
		})
	})

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("want exactly one record (no header), got %d:\n%s", len(lines), out)
	}
	fields := strings.Split(lines[0], "\t")
	if len(fields) != 8 {
		t.Fatalf("want 8 tab-separated fields, got %d: %q", len(fields), fields)
	}
	if fields[0] != "demo" || fields[1] != "win64" || fields[2] != "wine" {
		t.Errorf("identity fields wrong: %q", fields[:3])
	}
	if fields[3] != "1" || fields[4] != "2" {
		t.Errorf("app/appdata counts wrong: apps=%q appdata=%q", fields[3], fields[4])
	}
	if _, err := strconv.ParseInt(fields[5], 10, 64); err != nil {
		t.Errorf("size_bytes %q is not a plain integer (human units leaked): %v", fields[5], err)
	}
	if fields[6] != "ok" || fields[7] != "11.18" {
		t.Errorf("state/runner wrong: state=%q runner=%q", fields[6], fields[7])
	}
	if errOut != "" {
		t.Errorf("porcelain must not write commentary to stderr, got %q", errOut)
	}
}

func TestPorcelainApps(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	for _, name := range []string{"alpha", "beta"} {
		m := internal.NewManifest(cfh, name, "System/Wine/11.18")
		m.Apps = []internal.ManifestApp{{Name: "Shared", Path: "Applications/Shared", Exe: "shared.exe"}}
		m.AppData = []internal.ManifestAppData{{App: "Shared", Local: "Internal/Shared"}}
		if err := m.Save(filepath.Join(cfh.Manifests, name+".toml")); err != nil {
			t.Fatal(err)
		}
	}

	out := testutil.CaptureStdout(t, func() {
		if err := Run(cfh, Options{Porcelain: true, AppsView: true}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})

	want := []string{
		"Shared\talpha\tapps",
		"Shared\talpha\tappdata",
		"Shared\tbeta\tapps",
		"Shared\tbeta\tappdata",
	}
	got := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("want %d records, got %d:\n%s", len(want), len(got), out)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("record %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestPorcelainEscapesFreeFormFields(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	// a tab in an app name would otherwise invent a field and break the record
	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	m.Apps = []internal.ManifestApp{{Name: "Weird\tName", Path: "Applications/Weird", Exe: "weird.exe"}}
	if err := m.Save(filepath.Join(cfh.Manifests, "demo.toml")); err != nil {
		t.Fatal(err)
	}

	out := testutil.CaptureStdout(t, func() {
		if err := Run(cfh, Options{Porcelain: true, AppsView: true}); err != nil {
			t.Fatalf("Run: %v", err)
		}
	})

	fields := strings.Split(strings.TrimRight(out, "\n"), "\t")
	if len(fields) != 3 {
		t.Fatalf("a tab in a name became a field separator: %q", fields)
	}
	if fields[0] != `Weird\tName` {
		t.Errorf("want the tab escaped as \\t, got %q", fields[0])
	}
}

func TestPorcelainRejectsNoSizes(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	err := Run(cfh, Options{Porcelain: true, NoSizes: true})
	if err == nil {
		t.Fatal("--porcelain --no-sizes must be rejected, not silently resolved")
	}
	if !strings.Contains(err.Error(), "no-sizes") {
		t.Errorf("error should name the conflicting flag, got %v", err)
	}
}

package migrate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"Cellar/internal"

	"Cellar/internal/testutil"
)

func TestNormalizeScopes(t *testing.T) {
	cases := []struct {
		in      []string
		want    []string
		wantErr bool
	}{
		{nil, []string{"local", "roaming", "program-data"}, false},
		{[]string{"local"}, []string{"local"}, false},
		{[]string{"roaming", "local"}, []string{"roaming", "local"}, false},
		{[]string{"local", "local"}, []string{"local"}, false},
		{[]string{"local", "bogus"}, nil, true},
		{[]string{"Local"}, nil, true}, // the CLI speaks lowercase only
	}
	for _, c := range cases {
		got, err := normalizeScopes(c.in)
		if (err != nil) != c.wantErr {
			t.Errorf("normalizeScopes(%v) err = %v, wantErr %v", c.in, err, c.wantErr)
			continue
		}
		if !c.wantErr && !slices.Equal(got, c.want) {
			t.Errorf("normalizeScopes(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestMatchesAnyPattern(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		want     bool
	}{
		{"Microsoft", []string{"microsoft*"}, true},
		{"MicrosoftEdge", []string{"microsoft*"}, true},
		{"TestApp", []string{"microsoft*"}, false},
		{"Temp", []string{"temp"}, true},       // case-insensitive on both sides
		{"MyApp", []string{"  myapp  "}, true}, // trimmed
		{"MyApp", []string{"", "  "}, false},   // empty patterns ignored
		{"MyApp", []string{"[bad"}, false},     // an invalid glob must not match
		{"{GUID}", []string{"{*}"}, true},
	}
	for _, c := range cases {
		if got := matchesAnyPattern(c.name, c.patterns); got != c.want {
			t.Errorf("matchesAnyPattern(%q, %v) = %v, want %v", c.name, c.patterns, got, c.want)
		}
	}
}

func TestClassifyAppDataEntry(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))

	// plain directory, no target yet: move
	src := filepath.Join(t.TempDir(), "TestApp")
	testutil.WriteFile(t, filepath.Join(src, "f"), "x")
	if status, target := classifyAppDataEntry(cfh, src, "Internal", "", "TestApp", false); status != "move" || target != "Internal/TestApp" {
		t.Errorf("plain dir: (%q,%q), want (move, Internal/TestApp)", status, target)
	}

	// namespace lands in the target path
	if _, target := classifyAppDataEntry(cfh, src, "Internal", "ns1", "TestApp", false); target != "Internal/ns1/TestApp" {
		t.Errorf("namespaced target = %q", target)
	}

	// existing empty target is reusable; non-empty is a conflict
	if err := os.MkdirAll(filepath.Join(cfh.SupportApplications, "Internal/EmptyApp"), 0o755); err != nil {
		t.Fatal(err)
	}
	emptySrc := filepath.Join(t.TempDir(), "EmptyApp")
	if err := os.MkdirAll(emptySrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if status, _ := classifyAppDataEntry(cfh, emptySrc, "Internal", "", "EmptyApp", false); status != "empty-target" {
		t.Errorf("empty target: status = %q, want empty-target", status)
	}

	testutil.WriteFile(t, filepath.Join(cfh.SupportApplications, "Internal/FullApp/keep.txt"), "x")
	fullSrc := filepath.Join(t.TempDir(), "FullApp")
	if err := os.MkdirAll(fullSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if status, _ := classifyAppDataEntry(cfh, fullSrc, "Internal", "", "FullApp", false); status != "conflict" {
		t.Errorf("non-empty target: status = %q, want conflict", status)
	}

	// already externalised: the link resolves inside Support/Applications
	alreadyTgt := filepath.Join(cfh.SupportApplications, "Internal/Moved")
	if err := os.MkdirAll(alreadyTgt, 0o755); err != nil {
		t.Fatal(err)
	}
	alreadyLink := filepath.Join(t.TempDir(), "Moved")
	testutil.SymlinkOrSkip(t, alreadyTgt, alreadyLink)
	if status, target := classifyAppDataEntry(cfh, alreadyLink, "Internal", "", "Moved", true); status != "already" || target != "Internal/Moved" {
		t.Errorf("existing link: (%q,%q), want (already, Internal/Moved)", status, target)
	}

	// a link pointing outside the pool is foreign, not ours to move
	foreignTgt := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(foreignTgt, 0o755); err != nil {
		t.Fatal(err)
	}
	foreignLink := filepath.Join(t.TempDir(), "Foreign")
	testutil.SymlinkOrSkip(t, foreignTgt, foreignLink)
	if status, _ := classifyAppDataEntry(cfh, foreignLink, "Internal", "", "Foreign", true); status != "foreign-link" {
		t.Errorf("foreign link: status = %q, want foreign-link", status)
	}

	// a broken link is skipped rather than followed
	dangling := filepath.Join(t.TempDir(), "Dangling")
	testutil.SymlinkOrSkip(t, filepath.Join(t.TempDir(), "gone"), dangling)
	if status, _ := classifyAppDataEntry(cfh, dangling, "Internal", "", "Dangling", true); status != "dangling" {
		t.Errorf("dangling link: status = %q, want dangling", status)
	}
}

func TestMergeManifestAppData(t *testing.T) {
	m := &internal.Manifest{AppData: []internal.ManifestAppData{{App: "Existing", Local: "Internal/Existing"}}}

	changed := mergeManifestAppData(m, []appDataCandidate{
		{App: "Existing", Scope: "roaming", Target: "Private/Existing"},
		{App: "Fresh", Scope: "local", Target: "Internal/Fresh"},
	})
	if !changed {
		t.Fatal("merge reported no change")
	}
	if len(m.AppData) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(m.AppData), m.AppData)
	}
	if m.AppData[0].Roaming != "Private/Existing" {
		t.Errorf("existing entry not updated: %+v", m.AppData[0])
	}
	if m.AppData[1].App != "Fresh" || m.AppData[1].Local != "Internal/Fresh" {
		t.Errorf("new entry wrong: %+v", m.AppData[1])
	}

	// replaying the same candidates is a no-op: this is what makes --apply idempotent
	if mergeManifestAppData(m, []appDataCandidate{
		{App: "Existing", Scope: "roaming", Target: "Private/Existing"},
		{App: "Fresh", Scope: "local", Target: "Internal/Fresh"},
	}) {
		t.Error("second merge reported a change")
	}
}

func TestMoveAndLinkAppData(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "users/tester/AppData/Local/TestApp")
	testutil.WriteFile(t, filepath.Join(src, "cache/blob.bin"), "payload")
	tgt := filepath.Join(base, "Support/Internal/TestApp")

	if err := moveAndLinkAppData(src, tgt, false); err != nil {
		t.Fatalf("moveAndLinkAppData: %v", err)
	}

	info, err := os.Lstat(src)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("source was not replaced with a symlink")
	}
	if got := testutil.ReadFile(t, filepath.Join(src, "cache/blob.bin")); got != "payload" {
		t.Errorf("content through the link = %q", got)
	}
	if got := testutil.ReadFile(t, filepath.Join(tgt, "cache/blob.bin")); got != "payload" {
		t.Errorf("moved content = %q", got)
	}
}

func TestMoveAndLinkAppDataDryRun(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "TestApp")
	testutil.WriteFile(t, filepath.Join(src, "f"), "x")
	tgt := filepath.Join(base, "Support/TestApp")

	if err := moveAndLinkAppData(src, tgt, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if info, err := os.Lstat(src); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Error("dry run replaced the source with a symlink")
	}
	if _, err := os.Stat(tgt); !os.IsNotExist(err) {
		t.Error("dry run created the target")
	}
}

func TestCopyDirTree(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "src")
	testutil.WriteFile(t, filepath.Join(src, "a.txt"), "A")
	testutil.WriteFile(t, filepath.Join(src, "sub/b.txt"), "B")
	testutil.SymlinkOrSkip(t, "/somewhere/else", filepath.Join(src, "link"))

	dst := filepath.Join(base, "dst")
	if err := copyDirTree(src, dst); err != nil {
		t.Fatalf("copyDirTree: %v", err)
	}

	if got := testutil.ReadFile(t, filepath.Join(dst, "a.txt")); got != "A" {
		t.Errorf("a.txt = %q", got)
	}
	if got := testutil.ReadFile(t, filepath.Join(dst, "sub/b.txt")); got != "B" {
		t.Errorf("sub/b.txt = %q", got)
	}
	if got, err := os.Readlink(filepath.Join(dst, "link")); err != nil || got != "/somewhere/else" {
		t.Errorf("symlink not recreated verbatim: %q %v", got, err)
	}
}

// TestAppDataApplyIsIdempotent drives the destructive path end to end twice:
// move out, symlink back, rewrite the manifest, then confirm the replay is a
// no-op that leaves the manifest byte-identical.
func TestAppDataApplyIsIdempotent(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	prefix := filepath.Join(cfh.Prefixes, "demo")
	testutil.MakePrefix(t, prefix)

	userDir := filepath.Join(prefix, "drive_c/users/tester")
	testutil.WriteFile(t, filepath.Join(userDir, "AppData/Local/TestApp/data.bin"), "local")
	testutil.WriteFile(t, filepath.Join(userDir, "AppData/Roaming/TestApp/settings.ini"), "roaming")

	m := internal.NewManifest(cfh, "demo", "System/Wine/11.18")
	m.WineUser = "tester"
	manifestPath := filepath.Join(cfh.Manifests, "demo.toml")
	if err := m.Save(manifestPath); err != nil {
		t.Fatal(err)
	}

	opts := AppDataOptions{PrefixArg: "demo", Apply: true, Only: []string{"TestApp"}}
	if err := AppData(cfh, opts); err != nil {
		t.Fatalf("AppData: %v", err)
	}

	link := filepath.Join(userDir, "AppData/Local/TestApp")
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("Local/TestApp was not symlinked: %v", err)
	}
	if got := testutil.ReadFile(t, filepath.Join(link, "data.bin")); got != "local" {
		t.Errorf("content through the link = %q", got)
	}
	if got := testutil.ReadFile(t, filepath.Join(cfh.SupportApplications, "Internal/TestApp/data.bin")); got != "local" {
		t.Errorf("moved content = %q", got)
	}
	if got := testutil.ReadFile(t, filepath.Join(cfh.SupportApplications, "Private/TestApp/settings.ini")); got != "roaming" {
		t.Errorf("roaming content = %q", got)
	}

	back, err := internal.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("manifest no longer loads: %v", err)
	}
	if len(back.AppData) != 1 || back.AppData[0].Local != "Internal/TestApp" || back.AppData[0].Roaming != "Private/TestApp" {
		t.Fatalf("manifest appdata = %+v", back.AppData)
	}

	before := testutil.ReadFile(t, manifestPath)
	if err := AppData(cfh, opts); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if after := testutil.ReadFile(t, manifestPath); after != before {
		t.Error("the second apply rewrote the manifest")
	}
}

func TestAppDataDryRunLeavesPoolAlone(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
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
	before := testutil.ReadFile(t, manifestPath)

	if err := AppData(cfh, AppDataOptions{PrefixArg: "demo", Only: []string{"TestApp"}}); err != nil {
		t.Fatalf("dry run: %v", err)
	}

	if info, err := os.Lstat(filepath.Join(userDir, "AppData/Local/TestApp")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Error("dry run replaced the source with a symlink")
	}
	if _, err := os.Stat(filepath.Join(cfh.SupportApplications, "Internal/TestApp")); !os.IsNotExist(err) {
		t.Error("dry run created the support target")
	}
	if after := testutil.ReadFile(t, manifestPath); after != before {
		t.Error("dry run rewrote the manifest")
	}
}

func TestAppDataValidation(t *testing.T) {
	cfh := internal.NewCellarFH(testutil.NewPool(t))
	testutil.MakePrefix(t, filepath.Join(cfh.Prefixes, "demo"))

	cases := []struct {
		name string
		opts AppDataOptions
		want string
	}{
		{"apply without a selection", AppDataOptions{PrefixArg: "demo", Apply: true}, "--all or --only"},
		{"bad namespace", AppDataOptions{PrefixArg: "demo", Namespace: "../x", NoManifest: true}, "namespace"},
		{"bad user", AppDataOptions{PrefixArg: "demo", WineUser: "a/b", NoManifest: true}, "user"},
		{"bad scope", AppDataOptions{PrefixArg: "demo", Scopes: []string{"nope"}, NoManifest: true}, "scope"},
		{"missing manifest", AppDataOptions{PrefixArg: "demo", Only: []string{"X"}}, "no manifest"},
	}
	for _, c := range cases {
		err := AppData(cfh, c.opts)
		if err == nil {
			t.Errorf("%s: expected an error", c.name)
			continue
		}
		if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(c.want)) {
			t.Errorf("%s: error %q does not mention %q", c.name, err, c.want)
		}
	}
}

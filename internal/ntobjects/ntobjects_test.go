package ntobjects

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"Cellar/internal"
	"Cellar/internal/testutil"
)

func TestParse(t *testing.T) {
	raw := strings.Join([]string{
		`\	Directory	-`,
		`\BaseNamedObjects	Directory	-`,
		`\BaseNamedObjects\Session	SymbolicLink	\Sessions\BNOLINKS`,
		`\BaseNamedObjects\__WINE_FONT_MUTEX__	Mutant	-`,
		`\??\c:	SymbolicLink	\/`,
	}, "\n")

	objects, err := Parse(bufio.NewScanner(strings.NewReader(raw)))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(objects) != 5 {
		t.Fatalf("got %d objects", len(objects))
	}
	if objects[2].Type != "SymbolicLink" || objects[2].Target != `\Sessions\BNOLINKS` {
		t.Errorf("link parsed as %+v", objects[2])
	}
	if objects[3].Target != "" {
		t.Errorf("a dash should mean no target, got %q", objects[3].Target)
	}
}

func TestParseRejectsMalformedLines(t *testing.T) {
	if _, err := Parse(bufio.NewScanner(strings.NewReader("just-one-field\n"))); err == nil {
		t.Fatal("a line without a type was accepted")
	}
}

func TestSnapshotIndexesParentsAndChildren(t *testing.T) {
	snap := NewSnapshot([]Object{
		{Path: `\`, Type: "Directory"},
		{Path: `\Device`, Type: "Directory"},
		{Path: `\Device\HarddiskVolume1`, Type: "Device"},
		{Path: `\Device\Serial24`, Type: "Device"},
		{Path: `\??\C:`, Type: "SymbolicLink", Target: `\Device\HarddiskVolume1`},
	})

	if got := snap.Children(`\Device`); len(got) != 2 {
		t.Fatalf("children of \\Device = %v", got)
	}
	// Sorted, so a listing is stable between snapshots.
	if snap.Children(`\Device`)[0].Name() != "HarddiskVolume1" {
		t.Errorf("children not sorted: %v", snap.Children(`\Device`))
	}
	if _, ok := snap.Lookup(`\Device\Serial24`); !ok {
		t.Error("lookup by path failed")
	}
	if _, ok := snap.Lookup(`\nope`); ok {
		t.Error("lookup of a missing path succeeded")
	}
}

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{
		`\`:                `\`,
		`\Device`:          `\Device`,
		`\Device\`:         `\Device`,
		`\\Device\\Serial`: `\Device\Serial`,
		`Device/Serial`:    `\Device\Serial`,
		`/`:                `\`,
	} {
		if got := NormalizePath(in); got != want {
			t.Errorf("NormalizePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// Without wineserver there is still something honest to show: the drive letters
// Wine keeps on disk as dosdevices links, and the registry roots.
func TestOfflineSnapshotReadsDosdevices(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "Prefixes", "p")
	if err := os.MkdirAll(filepath.Join(prefix, "dosdevices"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(prefix, "drive_c")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(prefix, "dosdevices", "c:")); err != nil {
		t.Fatal(err)
	}

	cfh := cellarsForTest(t, root)
	snap := Offline(cfh, prefix)
	if !snap.Offline {
		t.Error("offline snapshot does not say it is offline")
	}
	link, ok := snap.Lookup(`\??\c:`)
	if !ok {
		t.Fatalf("drive letter missing from the offline view; got %v", snap.Objects)
	}
	if link.Target != target {
		t.Errorf("drive letter target = %q", link.Target)
	}
	if _, ok := snap.Lookup(`\Registry\Machine`); !ok {
		t.Error("registry root missing")
	}
}

func TestProbePathIsWrittenOnceAndExecutable(t *testing.T) {
	path, err := ProbePath("win64")
	if err != nil {
		t.Fatalf("ProbePath: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < 1024 {
		t.Errorf("embedded probe is %d bytes, want a real PE", info.Size())
	}
	again, err := ProbePath("win64")
	if err != nil || again != path {
		t.Errorf("second call = %q, %v; want the same path", again, err)
	}
	thirtyTwo, err := ProbePath("win32")
	if err != nil {
		t.Fatal(err)
	}
	if thirtyTwo == path {
		t.Error("a win32 prefix got the 64-bit probe")
	}
}

func cellarsForTest(t *testing.T, root string) internal.CellarFH {
	t.Helper()
	cfh, err := internal.NewCellarFH(root)
	if err != nil {
		t.Fatalf("NewCellarFH: %v", err)
	}
	return cfh
}

var _ = testutil.ReadFile

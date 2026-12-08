package obfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"Cellar/internal/ntobjects"
)

func sampleSnapshot() *ntobjects.Snapshot {
	return ntobjects.NewSnapshot([]ntobjects.Object{
		{Path: `\`, Type: "Directory"},
		{Path: `\BaseNamedObjects`, Type: "Directory"},
		{Path: `\BaseNamedObjects\Session`, Type: "SymbolicLink", Target: `\Sessions\BNOLINKS`},
		{Path: `\BaseNamedObjects\__WINE_FONT_MUTEX__`, Type: "Mutant"},
		{Path: `\Device`, Type: "Directory"},
		{Path: `\Device\HarddiskVolume1`, Type: "Device"},
		{Path: `\??`, Type: "Directory"},
		{Path: `\??\C:`, Type: "SymbolicLink", Target: `\??\C:\`},
	})
}

func TestLinkTargetIsRelativeWithinTheView(t *testing.T) {
	snap := sampleSnapshot()

	cases := map[string]string{
		// at the root: the target is a sibling
		`\BaseNamedObjects\Session`: "../Sessions/BNOLINKS",
		// self-referential volume mounts stay raw: ../??/C: would be a symlink loop
		`\??\C:`: `\??\C:\`,
	}
	for ntPath, want := range cases {
		obj, ok := snap.Lookup(ntPath)
		if !ok {
			t.Fatalf("%s missing from the fixture", ntPath)
		}
		if got := LinkTarget(snap, obj); got != want {
			t.Errorf("LinkTarget(%s) = %q, want %q", ntPath, got, want)
		}
	}
}

func TestSessionOf(t *testing.T) {
	for ntPath, want := range map[string]string{
		`\Sessions\1\BaseNamedObjects\Foo`: "1",
		`\Sessions\BNOLINKS`:               "BNOLINKS",
		`\Device`:                          "kernel",
		`\Registry\Machine`:                "kernel",
	} {
		if got := SessionOf(ntPath); got != want {
			t.Errorf("SessionOf(%q) = %q, want %q", ntPath, got, want)
		}
	}
}

func TestEscapeName(t *testing.T) {
	// NT names cannot contain the namespace separator, but they can contain a
	// slash, which would break POSIX lookup.
	if got := EscapeName("a/b"); got != "a%2Fb" {
		t.Errorf("EscapeName = %q", got)
	}
	if got := UnescapeName("a%2Fb"); got != "a/b" {
		t.Errorf("UnescapeName = %q", got)
	}
}

func TestSummary(t *testing.T) {
	snap := sampleSnapshot()
	obj, _ := snap.Lookup(`\BaseNamedObjects\__WINE_FONT_MUTEX__`)
	got := Summary(snap, obj)
	for _, want := range []string{"nt_path\t\\BaseNamedObjects\\__WINE_FONT_MUTEX__", "type\tMutant", "session\tkernel"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q:\n%s", want, got)
		}
	}
}

// The mount itself: skipped when the machine cannot mount FUSE (a container
// without /dev/fuse), because the filesystem is not what such a run is testing.
func TestServeMountsAReadableTree(t *testing.T) {
	if _, err := os.Stat("/dev/fuse"); err != nil {
		t.Skip("no /dev/fuse here")
	}
	mountpoint := t.TempDir()
	server, err := Serve(StaticSource(sampleSnapshot()), mountpoint, 0)
	if err != nil {
		t.Skipf("mount refused here: %v", err)
	}
	defer func() {
		_ = server.Unmount()
	}()

	entries, err := os.ReadDir(mountpoint)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{"BaseNamedObjects", "Device", "??"} {
		if !strings.Contains(joined, want) {
			t.Errorf("mountpoint is missing %q; got %v", want, names)
		}
	}

	link, err := os.Readlink(filepath.Join(mountpoint, "BaseNamedObjects", "Session"))
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if link != "../Sessions/BNOLINKS" {
		t.Errorf("Session -> %q", link)
	}

	body, err := os.ReadFile(filepath.Join(mountpoint, "BaseNamedObjects", "__WINE_FONT_MUTEX__"))
	if err != nil {
		t.Fatalf("read leaf: %v", err)
	}
	if !strings.Contains(string(body), "type\tMutant") {
		t.Errorf("leaf content = %q", body)
	}
	if Mounted(mountpoint) != true {
		t.Error("Mounted() does not see our own mount")
	}
	time.Sleep(10 * time.Millisecond)
}

// Package ntobjects projects a prefix's NT object manager namespace: the probe
// that asks wineserver from the inside, and the objects it reports.
package ntobjects

import (
	"bufio"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"Cellar/internal"
)

// The probe is a 19 KB PE built from probe/ntobjprobe.c; both widths are
// embedded because a win32 prefix can only run the 32-bit one.
//
//go:embed probe/ntobjprobe64.exe
var probe64 []byte

//go:embed probe/ntobjprobe32.exe
var probe32 []byte

// Object is one record from the namespace.
type Object struct {
	// Path is the NT path, always starting with a backslash: `\Device`, `\??\C:`.
	Path string
	// Type is what the object manager calls it: Directory, SymbolicLink, Mutant,
	// Event, Section, Device, Key...
	Type string
	// Target is where a symbolic link points, in NT terms. Empty otherwise.
	Target string
}

// IsDir reports a directory object, which becomes a real directory in the view.
func (o Object) IsDir() bool { return o.Type == "Directory" }

// IsLink reports a symbolic link object, which becomes a symlink in the view.
func (o Object) IsLink() bool { return o.Type == "SymbolicLink" }

// Parent is the NT path this object hangs under; "\" for top-level objects.
func (o Object) Parent() string {
	idx := strings.LastIndex(o.Path, `\`)
	if idx <= 0 {
		return `\`
	}
	return o.Path[:idx]
}

// Name is the last component of the path.
func (o Object) Name() string {
	idx := strings.LastIndex(o.Path, `\`)
	return o.Path[idx+1:]
}

// Snapshot is an immutable list of objects with the indexes the filesystem needs.
type Snapshot struct {
	Objects  []Object
	byPath   map[string]Object
	children map[string][]Object
	// Err records why a probe fell back to the offline view, so the mount can say
	// it is incomplete rather than pretending the namespace is that small.
	Err error
	// Offline is true when the snapshot did not come from wineserver.
	Offline bool
}

// NewSnapshot indexes a list of objects.
func NewSnapshot(objects []Object) *Snapshot {
	s := &Snapshot{
		Objects:  objects,
		byPath:   make(map[string]Object, len(objects)),
		children: make(map[string][]Object, len(objects)),
	}
	for _, o := range objects {
		s.byPath[o.Path] = o
		parent := o.Parent()
		s.children[parent] = append(s.children[parent], o)
	}
	for parent := range s.children {
		sort.Slice(s.children[parent], func(i, j int) bool {
			return s.children[parent][i].Name() < s.children[parent][j].Name()
		})
	}
	return s
}

// Lookup returns the object at an NT path.
func (s *Snapshot) Lookup(path string) (Object, bool) {
	clean := NormalizePath(path)
	if clean == `\` {
		return Object{Path: `\`, Type: "Directory"}, true
	}
	o, ok := s.byPath[clean]
	return o, ok
}

// Children returns the objects directly under an NT path.
func (s *Snapshot) Children(path string) []Object {
	return s.children[NormalizePath(path)]
}

// NormalizePath makes an NT path comparable: one leading backslash, no trailing
// one, no doubled separators.
func NormalizePath(path string) string {
	path = strings.ReplaceAll(path, "/", `\`)
	parts := strings.Split(path, `\`)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return `\`
	}
	return `\` + strings.Join(out, `\`)
}

// Parse reads the probe's TSV: path, type, target (or "-").
func Parse(r *bufio.Scanner) ([]Object, error) {
	var objects []Object
	for r.Scan() {
		line := r.Text()
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 {
			return nil, fmt.Errorf("malformed probe line %q", line)
		}
		obj := Object{Path: NormalizePath(fields[0]), Type: fields[1]}
		if len(fields) > 2 && fields[2] != "-" {
			obj.Target = fields[2]
		}
		objects = append(objects, obj)
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	return objects, nil
}

var probePathCache sync.Map // arch -> path on disk

// ProbePath writes the embedded probe out once per process and returns its path.
func ProbePath(arch string) (string, error) {
	width := "64"
	if strings.HasPrefix(strings.ToLower(arch), "win32") || arch == "x86" {
		width = "32"
	}
	if cached, ok := probePathCache.Load(width); ok {
		return cached.(string), nil
	}

	data := probe64
	if width == "32" {
		data = probe32
	}
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("cellar-obfs-%d", os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "ntobjprobe"+width+".exe")
	if info, err := os.Stat(path); err != nil || info.Size() != int64(len(data)) {
		if err := os.WriteFile(path, data, 0o700); err != nil {
			return "", err
		}
	}
	probePathCache.Store(width, path)
	return path, nil
}

// Probe runs the probe inside the prefix and returns what wineserver reported.
//
// This is the only part of Cellar that starts Wine against a prefix outside a
// session. It is read-only: the probe opens directory objects and queries them,
// and Wine writes nothing to the registry for doing so. If the prefix cannot be
// started, the caller gets an offline snapshot instead of an error.
func Probe(cfh internal.CellarFH, prefixName, runnerRel, arch, prefixDir string) *Snapshot {
	// Through a session first: the prefix on disk is untouched even if the probe
	// or the Wine it starts misbehaves. That needs unshare; without it the direct
	// run below is still read-only, it is just not isolated.
	var firstErr error
	if snap, err := ProbeViaSession(cfh, prefixName, runnerRel, arch, prefixDir); err == nil {
		return snap
	} else {
		firstErr = err
	}
	if snap, err := probe(cfh, runnerRel, arch, prefixDir); err == nil {
		return snap
	}
	fallback := Offline(cfh, prefixDir)
	fallback.Err = firstErr
	return fallback
}

func probe(cfh internal.CellarFH, runnerRel, arch, prefixDir string) (*Snapshot, error) {
	if runnerRel == "" {
		return nil, errors.New("no runner in the manifest")
	}
	runnerDir := internal.ResolvePath(cfh, runnerRel)
	wineBin := filepath.Join(runnerDir, "bin/wine")
	if info, err := os.Stat(wineBin); err != nil || info.IsDir() {
		return nil, fmt.Errorf("wine missing: %s", wineBin)
	}

	exe, err := ProbePath(arch)
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(wineBin, exe)
	cmd.Env = append(os.Environ(),
		"WINEPREFIX="+prefixDir,
		"WINEDEBUG=-all",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	objects, parseErr := Parse(scanner)
	waitErr := cmd.Wait()
	if parseErr != nil {
		return nil, parseErr
	}
	if waitErr != nil && len(objects) == 0 {
		return nil, fmt.Errorf("probe failed: %w", waitErr)
	}
	if len(objects) == 0 {
		return nil, errors.New("probe returned no objects")
	}
	return NewSnapshot(objects), nil
}

// Offline builds the part of the namespace that can be read without wineserver:
// the drive letters from dosdevices, and the two registry roots. Wine keeps the
// \?? links on disk as symlinks under dosdevices, which is why this much works.
func Offline(cfh internal.CellarFH, prefixDir string) *Snapshot {
	objects := []Object{
		{Path: `\`, Type: "Directory"},
		{Path: `\??`, Type: "Directory"},
		{Path: `\Registry`, Type: "Directory"},
		{Path: `\Registry\Machine`, Type: "Directory"},
		{Path: `\Registry\User`, Type: "Directory"},
		{Path: `\DosDevices`, Type: "SymbolicLink", Target: `\??`},
		{Path: `\BaseNamedObjects`, Type: "Directory"},
	}

	entries, err := os.ReadDir(filepath.Join(prefixDir, "dosdevices"))
	if err == nil {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, name := range names {
			target, err := os.Readlink(filepath.Join(prefixDir, "dosdevices", name))
			if err != nil {
				continue
			}
			objects = append(objects, Object{
				Path:   `\??\` + name,
				Type:   "SymbolicLink",
				Target: target,
			})
		}
	}
	snap := NewSnapshot(objects)
	snap.Offline = true
	return snap
}

package ntobjects

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"

	"Cellar/internal"
	"Cellar/internal/run"
)

// ProbeViaSession runs the probe the way every other Windows process in Cellar is
// run: inside a throwaway overlay session, in the sandbox, with its registry
// writes discarded.
//
// That matters for two reasons. Nothing the probe starts can reach the prefix on
// disk, so a view can be taken of a prefix that is in use without committing
// anything to it. And the session is where the pool's paths are already set up,
// so the answer is read off a pool path instead of being piped back through
// unshare and bwrap, which cannot be captured.
func ProbeViaSession(cfh internal.CellarFH, prefixName, runnerRel, arch, prefixDir string) (*Snapshot, error) {
	probeHost, err := InstallProbe(cfh, arch)
	if err != nil {
		return nil, err
	}

	outDir := filepath.Join(cfh.CacheDir(prefixName), "obfs")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	outHost := filepath.Join(outDir, "ntobj.tsv")
	_ = os.Remove(outHost)

	opts := run.Options{
		Name:    prefixName,
		App:     windowsPath(probeHost),
		Args:    []string{"-o", windowsPath(outHost)},
		Discard: true,
	}
	if err := run.Run(cfh, opts); err != nil {
		_ = os.Remove(outHost)
		return nil, err
	}

	data, err := os.ReadFile(outHost)
	_ = os.Remove(outHost)
	_ = os.Remove(outDir)
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	objects, err := Parse(scanner)
	if err != nil {
		return nil, err
	}
	if len(objects) == 0 {
		return nil, os.ErrNotExist
	}
	return NewSnapshot(objects), nil
}

// InstallProbe puts the embedded probe in the pool's component layer, where the
// sandbox binds it read-only. It is a component, not state: the same bytes every
// time, and re-written only when they changed.
func InstallProbe(cfh internal.CellarFH, arch string) (string, error) {
	width := "64"
	if strings.HasPrefix(strings.ToLower(arch), "win32") || arch == "x86" {
		width = "32"
	}
	data := probe64
	if width == "32" {
		data = probe32
	}
	dir := filepath.Join(cfh.System, "NTObj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "ntobjprobe"+width+".exe")
	if info, err := os.Stat(path); err == nil && info.Size() == int64(len(data)) {
		return path, nil
	}
	if err := os.WriteFile(path, data, 0o755); err != nil {
		return "", err
	}
	return path, nil
}

// windowsPath turns a pool path into the drive-Z path Wine sees inside a session.
// Z: is the sandbox's root, and the pool is bound at the same path it has on the
// host, so the mapping is mechanical.
func windowsPath(hostPath string) string {
	return `Z:` + strings.ReplaceAll(hostPath, "/", `\`)
}

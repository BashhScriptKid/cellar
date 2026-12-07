package internal

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/BurntSushi/toml"
)

// CoreMeta says where a prefix's core came from. Without it a core is just two
// hives of unknown provenance: it may be what a fresh wineboot produces — the
// thing a rebuild reproduces — or a snapshot of a prefix that had already
// drifted, in which case comparing against it hides exactly what it should show.
type CoreMeta struct {
	Fresh    bool      `toml:"fresh"`
	Runner   string    `toml:"runner"`
	Arch     string    `toml:"arch"`
	Wineboot string    `toml:"wineboot,omitempty"`
	Created  time.Time `toml:"created"`
}

// CoreMetaPath is the provenance file that sits beside the core hives.
func CoreMetaPath(cfh CellarFH, prefixName string) string {
	return filepath.Join(cfh.CoreDir(prefixName), "core.toml")
}

// LoadCoreMeta reads a core's provenance. Unknown keys are an error, like every
// other file the pool parses.
func LoadCoreMeta(cfh CellarFH, prefixName string) (CoreMeta, error) {
	var meta CoreMeta
	md, err := toml.DecodeFile(CoreMetaPath(cfh, prefixName), &meta)
	if err != nil {
		return meta, err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return meta, fmt.Errorf("%s: unknown key %q", CoreMetaPath(cfh, prefixName), undecoded[0])
	}
	return meta, nil
}

// SaveCoreMeta writes provenance atomically.
func SaveCoreMeta(cfh CellarFH, prefixName string, meta CoreMeta) error {
	path := CoreMetaPath(cfh, prefixName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "core-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if err := toml.NewEncoder(tmp).Encode(meta); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// CoreTrusted reports whether a prefix's core may be used as the reference for
// "what a rebuild would produce". A core with no provenance is not trusted:
// unknown origin is not the same as fresh.
func CoreTrusted(cfh CellarFH, prefixName string) bool {
	meta, err := LoadCoreMeta(cfh, prefixName)
	return err == nil && meta.Fresh
}

package internal

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

type Manifest struct {
	Runner    string            `toml:"runner"`
	Prefix    string            `toml:"prefix,omitempty"`
	Arch      string            `toml:"arch,omitempty"`
	WineUser  string            `toml:"wine_user,omitempty"`
	Launcher  string            `toml:"launcher,omitempty"`
	DXVK      string            `toml:"dxvk,omitempty"`
	VKD3D     string            `toml:"vkd3d,omitempty"`
	VCXX      string            `toml:"vcxx,omitempty"`
	Mono      string            `toml:"mono,omitempty"`
	Gecko     string            `toml:"gecko,omitempty"`
	Dotnet    string            `toml:"dotnet,omitempty"`
	HomeBind  string            `toml:"home_bind,omitempty"`
	AppDrive  string            `toml:"app_drive,omitempty"`
	UnixDrive string            `toml:"unix_drive,omitempty"`
	Fonts     []string          `toml:"fonts,omitempty"`
	Bridges   map[string]string `toml:"bridges,omitempty"`
	// Mounts binds a host path into the pool for this prefix only: the alias
	// appears at Support/Prefixes/Mounts/<prefix>/<alias>, and run binds the host
	// path there, so a drive letter can point at something inside the pool.
	Mounts map[string]string `toml:"mounts,omitempty"`
	// DOSDevices maps a drive letter or device name to a pool path, e.g.
	// d = "Support/Prefixes/Mounts/games/games". c: and z: are Wine's, and the
	// letters used by app_drive and unix_drive are refused.
	DOSDevices map[string]string `toml:"dosdevices,omitempty"`
	Apps       []ManifestApp     `toml:"apps,omitempty"`
	AppData    []ManifestAppData `toml:"appdata,omitempty"`
}

type ManifestApp struct {
	Name         string `toml:"name"`
	Path         string `toml:"path"`
	Exe          string `toml:"exe"`
	ProgramFiles bool   `toml:"program_files,omitempty"`
}

type ManifestAppData struct {
	App         string `toml:"app"`
	Local       string `toml:"local,omitempty"`
	Roaming     string `toml:"roaming,omitempty"`
	ProgramData string `toml:"program_data,omitempty"`
}

// NewManifest initializes a Manifest with Cellar defaults.
func NewManifest(cfh CellarFH, name, runner string) Manifest {
	return Manifest{
		Prefix:    name,
		Runner:    runner,
		Arch:      "win64",
		HomeBind:  cfh.User,
		AppDrive:  "d",
		UnixDrive: "x",
		Bridges: map[string]string{
			"media": "/media",
			"mnt":   "/mnt",
		},
	}
}

// ResolveManifestPath accepts either a direct file path or a prefix name
// and resolves it to an existing .toml manifest under cfh.Manifests.
func ResolveManifestPath(cfh CellarFH, arg string) (string, error) {
	if strings.Contains(arg, "/") || strings.HasSuffix(arg, ".toml") {
		if st, err := os.Stat(arg); err == nil && !st.IsDir() {
			return arg, nil
		}
		return "", fmt.Errorf("manifest file not found: %s", arg)
	}

	cand := filepath.Join(cfh.Manifests, arg+".toml")
	if st, err := os.Stat(cand); err == nil && !st.IsDir() {
		return cand, nil
	}
	return "", fmt.Errorf("no manifest for %q in %s", arg, cfh.Manifests)
}

// LoadManifest reads a TOML manifest from disk, applying defaults for omitted scalars.
func LoadManifest(path string) (Manifest, error) {
	m := Manifest{
		Arch:      "win64",
		HomeBind:  "/Windows/User",
		AppDrive:  "d",
		UnixDrive: "x",
	}

	md, err := toml.DecodeFile(path, &m)
	if err != nil {
		return Manifest{}, fmt.Errorf("decode manifest %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return Manifest{}, fmt.Errorf("manifest %s: unknown keys %v", path, undecoded)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, fmt.Errorf("manifest %s: %w", path, err)
	}

	return m, nil
}

// Validate checks the keys whose meaning is a position in the pool or the
// sandbox, where a plausible-looking value would silently point somewhere else.
func (m Manifest) Validate() error {
	for alias, target := range m.Mounts {
		if !mountAlias.MatchString(alias) {
			return fmt.Errorf("mount alias %q: use letters, digits, - and _ only", alias)
		}
		if !filepath.IsAbs(target) {
			return fmt.Errorf("mount %q: %q is not an absolute host path", alias, target)
		}
		if alias == "." || alias == ".." {
			return fmt.Errorf("mount alias %q is not a name", alias)
		}
	}

	reserved := map[string]string{
		strings.ToLower(m.AppDrive):  "app_drive",
		strings.ToLower(m.UnixDrive): "unix_drive",
	}
	for key, target := range m.DOSDevices {
		k := strings.ToLower(strings.TrimSuffix(key, ":"))
		switch {
		case k == "c" || k == "z":
			return fmt.Errorf("dosdevices %q: c: and z: belong to Wine", key)
		case len(k) == 1 && k[0] >= 'a' && k[0] <= 'z':
		case driveDeviceName.MatchString(k):
		default:
			return fmt.Errorf("dosdevices %q: use a single drive letter or com1..com9/lpt1..lpt9", key)
		}
		if owner, taken := reserved[k]; taken && owner != "" {
			return fmt.Errorf("dosdevices %q collides with %s = %q", key, owner, k)
		}
		if filepath.IsAbs(target) {
			return fmt.Errorf("dosdevices %q: %q must be a pool path, not a host path; bind the host path with [mounts] and point the letter at Support/Prefixes/Mounts/<prefix>/<alias>", key, target)
		}
		if cleaned := filepath.Clean(target); cleaned != target || strings.HasPrefix(target, "..") {
			return fmt.Errorf("dosdevices %q: %q is not a clean path inside the pool", key, target)
		}
	}
	return nil
}

var (
	mountAlias      = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	driveDeviceName = regexp.MustCompile(`^(com|lpt)[1-9]$`)
)

func LoadManifestByArg(cfh CellarFH, arg string) (Manifest, error) {
	path, err := ResolveManifestPath(cfh, arg)
	if err != nil {
		return Manifest{}, err
	}
	m, err := LoadManifest(path)
	if err != nil {
		return Manifest{}, err
	}
	if m.Prefix == "" {
		m.Prefix = strings.TrimSuffix(filepath.Base(path), ".toml")
	}
	return m, nil
}

// Save writes the manifest atomically via a temporary file in the target directory.
func (m Manifest) Save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create manifest dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".manifest-*.toml")
	if err != nil {
		return fmt.Errorf("create temp manifest: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // No-op once renamed

	if err := toml.NewEncoder(tmp).Encode(m); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("encode manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp manifest: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("chmod manifest: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace manifest: %w", err)
	}

	return nil
}

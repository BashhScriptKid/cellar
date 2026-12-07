package internal

import (
	"fmt"
	"os"
	"path/filepath"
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
	Apps      []ManifestApp     `toml:"apps,omitempty"`
	AppData   []ManifestAppData `toml:"appdata,omitempty"`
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

	return m, nil
}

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

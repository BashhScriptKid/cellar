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
	// Profile names a shared %USERPROFILE% layer under /Windows/Profile/. Several
	// prefixes can name the same one, which is the point: a save directory belongs
	// to a persona, not to the prefix that happened to run the game first.
	Profile string            `toml:"profile,omitempty"`
	Apps    []ManifestApp     `toml:"apps,omitempty"`
	AppData []ManifestAppData `toml:"appdata,omitempty"`
}

type ManifestApp struct {
	Name string `toml:"name"`
	Path string `toml:"path"`
	Exe  string `toml:"exe"`
	// Parent is where the payload hangs inside drive_c: "Program Files",
	// "Program Files (x86)", "Games", or "." for the drive root. Empty means the
	// payload is not a drive_c directory app at all and needs no link.
	Parent string `toml:"parent,omitempty"`
	// ProgramFiles is the pre-Parent spelling; read, then folded into Parent.
	ProgramFiles bool `toml:"program_files,omitempty"`
}

type ManifestAppData struct {
	App         string `toml:"app"`
	Local       string `toml:"local,omitempty"`        // AppData/Local      -> Internal/
	LocalLow    string `toml:"local_low,omitempty"`    // AppData/LocalLow   -> Protected/
	Roaming     string `toml:"roaming,omitempty"`      // AppData/Roaming    -> Private/
	ProgramData string `toml:"program_data,omitempty"` // ProgramData       -> Public/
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
	for i := range m.Apps {
		// Fold the legacy boolean, so one fact has one spelling in memory.
		if m.Apps[i].Parent != "" && m.Apps[i].ProgramFiles {
			return fmt.Errorf("app %q sets both parent and program_files", m.Apps[i].Name)
		}
		if m.Apps[i].Parent == "" && m.Apps[i].ProgramFiles {
			m.Apps[i].Parent = "Program Files"
			m.Apps[i].ProgramFiles = false
		}
	}

	if m.Profile != "" && !profileNamePattern.MatchString(m.Profile) {
		return fmt.Errorf("profile %q must be a name, not a path (letters, digits, . _ -)", m.Profile)
	}

	if err := m.validateAppDataPaths(); err != nil {
		return err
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
	mountAlias         = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	driveDeviceName    = regexp.MustCompile(`^(com|lpt)[1-9]$`)
	profileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// validAppName keeps an app name usable as the single path component it becomes
// under Support/. Characters that are merely awkward (a tab, a pipe) are fine:
// TOML holds them and porcelain escapes them.
func validAppName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("app name %q is not a name", name)
	}
	if strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("app name %q must be one path component", name)
	}
	return nil
}

// validateAppDataPaths keeps every AppData target a path inside
// Support/Applications: an absolute or climbing path would let a manifest point
// a prefix's stored state at anything on the host.
func (m Manifest) validateAppDataPaths() error {
	for _, entry := range m.AppData {
		if entry.App == "" {
			return fmt.Errorf("appdata entry with no app name")
		}
		if err := validAppName(entry.App); err != nil {
			return err
		}
		for label, rel := range map[string]string{
			"local":        entry.Local,
			"local_low":    entry.LocalLow,
			"roaming":      entry.Roaming,
			"program_data": entry.ProgramData,
		} {
			if rel == "" {
				continue
			}
			if filepath.IsAbs(rel) || filepath.Clean(rel) != rel || strings.HasPrefix(rel, "..") {
				return fmt.Errorf("appdata %s for %q: %q must be a clean path under Support/Applications", label, entry.App, rel)
			}
		}
	}
	for _, app := range m.Apps {
		if app.Name == "" {
			return fmt.Errorf("apps entry with no name")
		}
		if app.Parent != "" && app.Parent != "." {
			if filepath.IsAbs(app.Parent) || filepath.Clean(app.Parent) != app.Parent || strings.HasPrefix(app.Parent, "..") {
				return fmt.Errorf("app %q: parent %q must be a clean path inside drive_c", app.Name, app.Parent)
			}
		}
		if err := validAppName(app.Name); err != nil {
			return err
		}
	}
	return nil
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

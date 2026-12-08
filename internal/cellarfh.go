package internal

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"

	"Cellar/internal/cfh"
)

// Pure path layout (no env lookups, no I/O, deterministic string math).
type Layout struct {
	Root                          string
	Host                          string
	Prefixes                      string
	Manifests                     string
	System                        string
	Applications                  string
	Support                       string
	SupportPrefixes               string
	SupportPrefixesRegistries     string
	SupportPrefixesCore           string
	SupportPrefixesProfile        string
	SupportPrefixesLibraries      string
	SupportPrefixesMounts         string
	SupportFonts                  string
	SupportApplications           string
	SupportApplicationsInternal   string
	SupportApplicationsPrivate    string
	SupportApplicationsPublic     string
	SupportApplicationsProtected  string
	SupportApplicationsRegistries string
	SupportCaches                 string
	SupportBackup                 string
	User                          string
	Unix                          string
	// NTObjects is where nt_objectmount projects a prefix's object manager
	// namespace. It exists only while something is mounted: an empty directory
	// tree left behind would be a lie about what the prefix is presenting.
	NTObjects string
	// Profile is the shared %USERPROFILE% layer: one directory per persona, so
	// several prefixes can present the same Documents, Saved Games and dotfiles.
	// It is deliberately not under Support/ — it is pool-wide payload, like
	// Applications, not the state of any one prefix.
	Profile string
}

func NewLayout(root string) Layout {
	root = cmp.Or(root, "/Windows")

	prefixes := filepath.Join(root, "Prefixes")
	support := filepath.Join(root, "Support")

	return Layout{
		Root:                          root,
		Host:                          "/",
		Prefixes:                      prefixes,
		Manifests:                     filepath.Join(prefixes, ".manifests"),
		System:                        filepath.Join(root, "System"),
		Applications:                  filepath.Join(root, "Applications"),
		User:                          filepath.Join(root, "User"),
		Unix:                          filepath.Join(root, "Unix"),
		Profile:                       filepath.Join(root, "Profile"),
		NTObjects:                     filepath.Join(root, "NT Objects"),
		Support:                       support,
		SupportPrefixes:               filepath.Join(support, "Prefixes"),
		SupportPrefixesRegistries:     filepath.Join(support, "Prefixes", "Registries"),
		SupportPrefixesCore:           filepath.Join(support, "Prefixes", "Core"),
		SupportPrefixesProfile:        filepath.Join(support, "Prefixes", "Profile"),
		SupportPrefixesLibraries:      filepath.Join(support, "Prefixes", "Libraries"),
		SupportPrefixesMounts:         filepath.Join(support, "Prefixes", "Mounts"),
		SupportFonts:                  filepath.Join(support, "Fonts"),
		SupportCaches:                 filepath.Join(support, "Cache"),
		SupportBackup:                 filepath.Join(support, "Backup"),
		SupportApplications:           filepath.Join(support, "Applications"),
		SupportApplicationsInternal:   filepath.Join(support, "Applications", "Internal"),
		SupportApplicationsPrivate:    filepath.Join(support, "Applications", "Private"),
		SupportApplicationsPublic:     filepath.Join(support, "Applications", "Public"),
		SupportApplicationsProtected:  filepath.Join(support, "Applications", "Protected"),
		SupportApplicationsRegistries: filepath.Join(support, "Applications", "Registries"),
	}
}

func (l Layout) ResolvePoolPath(rel string) string {
	if filepath.IsAbs(rel) {
		return filepath.Clean(rel)
	}
	return filepath.Join(l.Root, rel)
}

func (l Layout) PrefixDir(name string) string {
	return filepath.Join(l.Prefixes, name)
}

func (l Layout) ManifestFile(name string) string {
	return filepath.Join(l.Manifests, name+".toml")
}

func (l Layout) RegistryDir(appName string) string {
	return filepath.Join(l.SupportApplicationsRegistries, appName)
}

// ProfileDir holds the %USERPROFILE% directories a prefix keeps across rebuilds.
func (l Layout) ProfileDir(prefixName string) string {
	return filepath.Join(l.SupportPrefixesProfile, prefixName)
}

// LibrariesDir holds native DLLs an installer dropped into the prefix's system
// directories: state a rebuild cannot recreate.
func (l Layout) LibrariesDir(prefixName string) string {
	return filepath.Join(l.SupportPrefixesLibraries, prefixName)
}

// MountsDir holds the host paths this prefix has bound, one symlink per alias.
func (l Layout) MountsDir(prefixName string) string {
	return filepath.Join(l.SupportPrefixesMounts, prefixName)
}

// CoreDir holds the hives a prefix had when compose last created it: the state
// underneath whatever use has added since. It is a reference for diffs, not a
// backup — restoring it drops everything folded into fragments.
func (l Layout) CoreDir(prefixName string) string {
	return filepath.Join(l.SupportPrefixesCore, prefixName)
}

// CoreHive is where a prefix's core hive belongs. It does not fall back to the
// legacy Cache/Base location: one fact, one path. Migration is explicit
// (MigrateCore, or any compose), so a stale copy can never shadow a real core.
func (l Layout) CoreHive(prefixName, hive string) string {
	return filepath.Join(l.CoreDir(prefixName), hive+".reg")
}

// LegacyCoreHive is where cores lived before they were state: Support/Cache/Base.
// Read only by the migration; nothing else may depend on it, because Cache/ is
// meant to be deletable.
func (l Layout) LegacyCoreHive(prefixName, hive string) string {
	return filepath.Join(l.SupportCaches, "Base", prefixName+"."+hive+".reg")
}

// CacheBaseDir is the legacy core directory. Kept for the migration.
func (l Layout) CacheBaseDir() string {
	return filepath.Join(l.SupportCaches, "Base")
}

// NTObjectsDir is the mountpoint for one prefix's object manager view.
func (l Layout) NTObjectsDir(prefixName string) string {
	return filepath.Join(l.NTObjects, prefixName)
}

// SharedProfileDir is the persona a prefix can borrow its home from.
func (l Layout) SharedProfileDir(name string) string {
	return filepath.Join(l.Profile, name)
}

// CacheDir holds the prefix's disposable state: temp directories and installer
// caches. Everything under it may be deleted at any time, which is the point:
// an MSI repair cache survives a rebuild, but never has to.
func (l Layout) CacheDir(prefixName string) string {
	return filepath.Join(l.SupportCaches, prefixName)
}

// AnomalyDir holds whatever an installer wrote into drive_c and no other rule
// claimed: a sparse mirror of the paths that would otherwise be lost.
func (l Layout) AnomalyDir(prefixName string) string {
	return filepath.Join(l.SupportPrefixes, "Anomalies", prefixName)
}

// Runtime state (embeds Layout + host OS/env state).
type CellarFH struct {
	Layout

	RuntimeDir    string
	SessionRAM    string
	DefaultUser   string
	WinetricksBin string
}

// NewCellarFH resolves the pool layout for root, falling back to WIN_ROOT and
// then to /Windows. An explicit root is used as given: a wrong root is an error,
// not a reason to quietly operate on /Windows — that substitution would make a
// sandboxed test or a --root typo write to the live pool.
//
// It touches nothing: the session runtime directory is created by run, so that
// status and verify stay read-only.
func NewCellarFH(root string) (CellarFH, error) {
	pool := cmp.Or(root, os.Getenv("WIN_ROOT"), "/Windows")
	if info, err := os.Stat(pool); err != nil || !info.IsDir() {
		return CellarFH{}, fmt.Errorf("no Cellar pool at %s (set WIN_ROOT or --root)", pool)
	}
	layout := NewLayout(pool)

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = filepath.Join("/run/user", os.Getenv("UID"))
		if u, err := user.Current(); err == nil && u.Uid != "" {
			runtimeDir = filepath.Join("/run/user", u.Uid)
		}
	}

	defaultUser := os.Getenv("USER")
	if u, err := user.Current(); err == nil && u.Username != "" {
		defaultUser = u.Username
	}
	if defaultUser == "" {
		return CellarFH{}, fmt.Errorf("cannot determine the Windows account name; set USER")
	}

	winetricks := os.Getenv("WINETRICKS")
	if winetricks == "" {
		bundled := filepath.Join(layout.System, "Winetricks/20260125/winetricks")
		if info, err := os.Stat(bundled); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			winetricks = bundled
		} else if p, err := exec.LookPath("winetricks"); err == nil {
			winetricks = p
		}
	}

	return CellarFH{
		Layout:        layout,
		RuntimeDir:    filepath.Join(runtimeDir, "cellar"),
		SessionRAM:    cmp.Or(os.Getenv("CELLAR_SESSION_RAM"), "256M"),
		DefaultUser:   defaultUser,
		WinetricksBin: winetricks,
	}, nil
}

// PoolDirs lists the Cellar File Hierarchy: the directories a pool is made of
// whether or not anything has been put in them yet.
//
// The list itself lives in package cfh so the test fixtures use the same one.
// Two copies of the pool's shape drift, and the drift shows up as a test that
// fails for a reason nobody can see.
func (l Layout) PoolDirs() []string {
	dirs := make([]string, 0, len(cfh.Dirs))
	for _, rel := range cfh.Dirs {
		dirs = append(dirs, filepath.Join(l.Root, rel))
	}
	return dirs
}

// EnsurePoolDirs lays down the Cellar File Hierarchy. Every verb that writes to a
// pool calls it first, because "the pool is missing Profile/" is a state nobody
// should have to discover: it is the same four lines of mkdir -p in every place
// that matters, and now it is one function.
func EnsurePoolDirs(cfh CellarFH) error {
	for _, dir := range cfh.PoolDirs() {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// MissingPoolDirs reports the CFH directories a pool does not have. Read-only, so
// verify can use it without making the thing it is checking true by accident.
func MissingPoolDirs(cfh CellarFH) []string {
	var missing []string
	for _, dir := range cfh.PoolDirs() {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			missing = append(missing, dir)
		}
	}
	return missing
}

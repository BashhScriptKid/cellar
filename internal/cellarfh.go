package internal

import (
	"cmp"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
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
	SupportApplications           string
	SupportApplicationsInternal   string
	SupportApplicationsPrivate    string
	SupportApplicationsPublic     string
	SupportApplicationsRegistries string
	SupportCaches                 string
	Backup                        string
	User                          string
	Unix                          string
}

func NewLayout(root string) Layout {
	root = cmp.Or(root, "/Windows")

	prefixes := filepath.Join(root, "Prefixes")
	support := filepath.Join(root, "Support")
	supportApps := filepath.Join(support, "Applications")

	return Layout{
		Root:                          root,
		Host:                          "/",
		Prefixes:                      prefixes,
		Manifests:                     filepath.Join(prefixes, ".manifests"),
		System:                        filepath.Join(root, "System"),
		Applications:                  filepath.Join(root, "Applications"),
		Support:                       support,
		SupportApplications:           supportApps,
		SupportApplicationsInternal:   filepath.Join(supportApps, "Internal"),
		SupportApplicationsPrivate:    filepath.Join(supportApps, "Private"),
		SupportApplicationsPublic:     filepath.Join(supportApps, "Public"),
		SupportApplicationsRegistries: filepath.Join(supportApps, "Registries"),
		SupportCaches:                 filepath.Join(support, "Caches"),
		Backup:                        filepath.Join(support, "Backup"),
		User:                          filepath.Join(root, "User"),
		Unix:                          filepath.Join(root, "Unix"),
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

func (l Layout) CacheBaseDir() string {
	return filepath.Join(l.SupportCaches, "Base")
}

func (l Layout) CacheTempDir(prefixName string) string {
	return filepath.Join(l.SupportCaches, "Temp", prefixName)
}

// Runtime state (embeds Layout + host OS/env state).
type CellarFH struct {
	Layout

	RuntimeDir    string
	SessionRAM    string
	DefaultUser   string
	WinetricksBin string
}

func NewCellarFH(root string) CellarFH {
	layout := NewLayout(cmp.Or(root, os.Getenv("WIN_ROOT"), "/Windows"))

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
	defaultUser = cmp.Or(defaultUser, "bashh")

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
	}
}

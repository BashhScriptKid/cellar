package internal

import (
	"cmp"
	"os"
	"path/filepath"
)

// TODO: THIS IS A CRUDE VERSION.
//       Please rewrite this with proper receiver and structs
//       once codebase structure has been established.
//       (Or not. Too young to decide.)

type CellarFH struct {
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
}

func (cfh CellarFH) ResolvePoolPath(rel string) string {
	if filepath.IsAbs(rel) {
		return filepath.Clean(rel)
	}
	return filepath.Join(cfh.Root, rel)
}

func NewCellarFH(root string) CellarFH {
	root = cmp.Or(root, os.Getenv("WIN_ROOT"), "/Windows")

	prefixes := filepath.Join(root, "Prefixes")
	support := filepath.Join(root, "Support")

	return CellarFH{
		Root:                root,
		Host:                "/",
		System:              filepath.Join(root, "System"),
		Applications:        filepath.Join(root, "Applications"),
		User:                filepath.Join(root, "User"),
		Prefixes:            prefixes,
		Manifests:           filepath.Join(prefixes, ".manifests"),
		Support:             support,
		SupportApplications: filepath.Join(support, "Applications"),
		SupportCaches:       filepath.Join(support, "Caches"),
		Backup:              filepath.Join(support, "Backup"),
	}
}

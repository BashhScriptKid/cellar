package status

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"Cellar/internal"
)

type PrefixReport struct {
	Name         string
	Arch         string
	Mode         string
	AppCount     int
	AppDataCount int
	Size         string
	SizeBytes    int64
	State        string
	Runner       string
}

type PoolUsage struct {
	RelPath string
	Size    string
}

type Ownership struct {
	Kind   string // "apps" or "appdata"
	Prefix string
}

// AppOwnership records which prefixes declare an application, and how.
type AppOwnership struct {
	App     string
	Sources []Ownership
}

func checkUserDir(cfh internal.CellarFH) string {
	st, err := os.Lstat(cfh.User)
	if err != nil {
		return fmt.Sprintf("%s is missing; run will fail", cfh.User)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Sprintf("%s is a symlink; run cannot mount on it", cfh.User)
	}
	if !st.IsDir() {
		return fmt.Sprintf("%s is not a directory; run will fail", cfh.User)
	}
	return ""
}

func probePrefixes(cfh internal.CellarFH, names []string, includeSizes bool) []PrefixReport {
	reports := make([]PrefixReport, 0, len(names))
	for _, name := range names {
		prefix := filepath.Join(cfh.Prefixes, name)
		manifestPath, mErr := internal.ResolveManifestPath(cfh, name)
		hasManifest := mErr == nil

		var m internal.Manifest
		var loaded bool
		if hasManifest {
			if parsed, err := internal.LoadManifest(manifestPath); err == nil {
				m = parsed
				loaded = true
			}
		}

		arch := m.Arch
		mode := "-"
		runnerName := "-"
		if loaded {
			if m.Launcher != "" {
				mode = "launcher"
			} else {
				mode = "wine"
			}
			if m.Runner != "" {
				runnerName = filepath.Base(m.Runner)
			}
		}

		if arch == "" {
			if st, err := os.Stat(filepath.Join(prefix, "drive_c/windows/syswow64")); err == nil && st.IsDir() {
				arch = "win64"
			} else if st, err := os.Stat(filepath.Join(prefix, "drive_c/windows/system32")); err == nil && st.IsDir() {
				arch = "win32"
			} else {
				arch = "?"
			}
		}

		state := "ok"
		prefixInfo, prefixErr := os.Stat(prefix)
		isDir := prefixErr == nil && prefixInfo.IsDir()
		if !isDir {
			if hasManifest {
				state = "no-prefix"
			} else {
				state = "missing"
			}
		} else if !internal.IsWinePrefix(prefix) {
			state = "incomplete"
		} else if !hasManifest {
			state = "no-manifest"
		}

		size := "-"
		sizeBytes := int64(0)
		if includeSizes && isDir {
			// one walk: apparent size is the expensive part of status
			sizeBytes = internal.DirApparentSize(prefix)
			size = internal.FormatHumanSize(sizeBytes)
		}

		reports = append(reports, PrefixReport{
			Name:         name,
			Arch:         arch,
			Mode:         mode,
			AppCount:     len(m.Apps),
			AppDataCount: len(m.AppData),
			Size:         size,
			SizeBytes:    sizeBytes,
			State:        state,
			Runner:       runnerName,
		})
	}
	return reports
}

func probePools(cfh internal.CellarFH) []PoolUsage {
	// NB: never walk cfh.Host ("/") here - that is the whole filesystem, not
	// a pool tree. The bridges mountpoint is the last pool directory.
	dirs := []string{
		cfh.System,
		cfh.Applications,
		cfh.Support,
		cfh.User,
		filepath.Join(cfh.Root, "Unix"),
	}
	var pools []PoolUsage
	for _, d := range dirs {
		if _, err := os.Lstat(d); err != nil {
			continue
		}
		rel, ok := internal.SubPath(cfh.Root, d)
		if !ok {
			rel = d
		}
		pools = append(pools, PoolUsage{
			RelPath: rel,
			Size:    internal.FormatHumanSize(internal.DirApparentSize(d)),
		})
	}
	return pools
}

func probeApps(cfh internal.CellarFH, names []string) []AppOwnership {
	owners := map[string][]Ownership{}
	for _, name := range names {
		manifestPath, err := internal.ResolveManifestPath(cfh, name)
		if err != nil {
			continue
		}
		m, err := internal.LoadManifest(manifestPath)
		if err != nil {
			continue
		}
		for _, a := range m.Apps {
			if a.Name != "" {
				owners[a.Name] = append(owners[a.Name], Ownership{Kind: "apps", Prefix: name})
			}
		}
		for _, ad := range m.AppData {
			if ad.App != "" {
				owners[ad.App] = append(owners[ad.App], Ownership{Kind: "appdata", Prefix: name})
			}
		}
	}

	apps := make([]string, 0, len(owners))
	for app := range owners {
		apps = append(apps, app)
	}
	slices.Sort(apps)

	out := make([]AppOwnership, 0, len(apps))
	for _, app := range apps {
		out = append(out, AppOwnership{
			App:     app,
			Sources: owners[app],
		})
	}
	return out
}

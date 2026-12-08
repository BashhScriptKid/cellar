package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"Cellar/internal"
)

// wineBuiltinProgramDirs lists directories created automatically by wineboot
// inside Program Files / Program Files (x86) that belong to the Wine runtime
// rather than user-installed applications.
//
// Case-insensitive.
var wineBuiltinProgramDirs = map[string]struct{}{
	"Common Files":          {},
	"Internet Explorer":     {},
	"MSBuild":               {},
	"Microsoft.NET":         {}, // the dotnet/mono component install, not an app
	"Reference Assemblies":  {},
	"Uninstall Information": {},
	"Windows Defender":      {},
	"Windows Media Player":  {},
	"Windows NT":            {},
}

// driveCRoot marks the pass that looks directly under drive_c, where installers
// that ignore Program Files put themselves: C:\Games\, C:\GOG Games\,
// C:\<Vendor>\ and friends.
const driveCRoot = "."

// driveCRootReserved is what the drive root holds that is not an app payload.
var driveCRootReserved = map[string]struct{}{
	"windows":                   {},
	"users":                     {},
	"programdata":               {},
	"program files":             {},
	"program files (x86)":       {},
	"$recycle.bin":              {},
	"system volume information": {},
	"recycler":                  {},
}

type ApplicationsOptions struct {
	PrefixName string
	PrefixDir  string
	Only       []string // optional case-insensitive allowlist of directory names
	Exclude    []string // optional case-insensitive denylist of directory names
	DryRun     bool
}

type ExtractedApp struct {
	Name       string // canonical name under /Windows/Applications/<Name>
	ProgramDir string // "Program Files" or "Program Files (x86)"
	TargetDir  string // /Windows/Applications/<Name>/<ProgramDir>/<Name>
}

type ApplicationsResult struct {
	Apps    []ExtractedApp
	Skipped []string
}

// AppNames returns the deduplicated list of extracted application names ready
// to be appended to manifest.Apps.
func (r ApplicationsResult) AppNames() []string {
	seen := make(map[string]struct{}, len(r.Apps))
	names := make([]string, 0, len(r.Apps))
	for _, a := range r.Apps {
		if _, ok := seen[a.Name]; !ok {
			seen[a.Name] = struct{}{}
			names = append(names, a.Name)
		}
	}
	sort.Strings(names)
	return names
}

// Applications extracts user-installed application directories from
// drive_c/Program Files and drive_c/Program Files (x86) into
// /Windows/Applications/<AppName>/<ProgramDir>/<AppName>/ and symlinks them
// back so payloads survive compose --rebuild and can be shared across prefixes.
func Applications(cfh internal.CellarFH, opts ApplicationsOptions) (ApplicationsResult, error) {
	var res ApplicationsResult

	if opts.PrefixName == "" {
		opts.PrefixName = filepath.Base(opts.PrefixDir)
	}

	onlySet := toLowerSet(opts.Only)
	excludeSet := toLowerSet(opts.Exclude)
	// wineBuiltinProgramDirs is written the way Windows spells these, so the
	// lookup has to lower it too — comparing "Common Files" to "common files"
	// never matched and compose's own directories were extracted as apps.
	builtinSet := toLowerSet(keysOf(wineBuiltinProgramDirs))

	programRoots := []string{
		"Program Files",
		"Program Files (x86)",
		driveCRoot,
	}

	for _, progDir := range programRoots {
		rootPath := filepath.Join(opts.PrefixDir, "drive_c", progDir)
		entries, err := os.ReadDir(rootPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return res, fmt.Errorf("read %s: %w", rootPath, err)
		}

		for _, entry := range entries {
			name := entry.Name()
			lower := strings.ToLower(name)

			if _, builtin := builtinSet[lower]; builtin {
				continue
			}
			// The drive root also holds the prefix's own scaffolding, and a few
			// directories that belong to Wine or to another rule.
			if progDir == driveCRoot {
				if _, reserved := driveCRootReserved[lower]; reserved {
					continue
				}
			}
			if len(onlySet) > 0 {
				if _, ok := onlySet[lower]; !ok {
					res.Skipped = append(res.Skipped, name)
					continue
				}
			}
			if _, denied := excludeSet[lower]; denied {
				res.Skipped = append(res.Skipped, name)
				continue
			}

			src := filepath.Join(rootPath, name)
			info, err := os.Lstat(src)
			if err != nil {
				return res, err
			}

			// Skip symlinks (already managed by compose or externalized).
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				res.Skipped = append(res.Skipped, name)
				continue
			}

			// Ignore empty leftover folders (e.g., from an uninstaller).
			empty, err := isDirEmpty(src)
			if err != nil {
				return res, err
			}
			if empty {
				res.Skipped = append(res.Skipped, name)
				continue
			}

			// compose links C:\Program Files\<app.Name> at Applications/<app.Name>,
			// so the payload has to be the directory, not a Program Files tree
			// nested under it.
			appName := resolveCanonicalAppName(cfh, name)
			dst := filepath.Join(cfh.Applications, appName)

			if opts.DryRun {
				fmt.Fprintf(os.Stderr, "+ move %s -> %s (symlink)\n", src, dst)
				res.Apps = append(res.Apps, ExtractedApp{
					Name:       appName,
					ProgramDir: progDir,
					TargetDir:  dst,
				})
				continue
			}

			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return res, err
			}

			if err := moveDirMerge(src, dst); err != nil {
				return res, fmt.Errorf("extract application %s: %w", name, err)
			}

			if err := os.Symlink(dst, src); err != nil {
				return res, fmt.Errorf("symlink %s -> %s: %w", src, dst, err)
			}

			res.Apps = append(res.Apps, ExtractedApp{
				Name:       appName,
				ProgramDir: progDir,
				TargetDir:  dst,
			})
		}
	}

	return res, nil
}

// resolveCanonicalAppName reuses an existing case-matched directory name under
// /Windows/Applications or /Windows/Support/Applications (for example, if
// migrate-appdata already extracted matching AppData) so payloads, AppData,
// and registry fragments stay grouped under one app name.
func resolveCanonicalAppName(cfh internal.CellarFH, rawName string) string {
	// Support/Applications/{Internal,Private,Public,Registries} are buckets, not
	// app names: adopting one because an app happens to be called "Internal"
	// would file its payload under someone else's directory.
	if isAppDataBucket(rawName) {
		return rawName
	}
	for _, base := range []string{cfh.Applications, cfh.SupportApplications} {
		if base == "" {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() && strings.EqualFold(e.Name(), rawName) {
				return e.Name()
			}
		}
	}
	return rawName
}

func keysOf(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func toLowerSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" {
			set[strings.ToLower(trimmed)] = struct{}{}
		}
	}
	return set
}

// isAppDataBucket reports names reserved by Support/Applications.
func isAppDataBucket(name string) bool {
	switch strings.ToLower(name) {
	case "internal", "private", "public", "registries":
		return true
	}
	return false
}

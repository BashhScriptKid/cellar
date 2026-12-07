package internal

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"Cellar/internal/registry"
)

type DriftReport struct {
	HasBaseline     bool
	CoreTrusted     bool
	HasFragments    bool
	UntrackedKeys   int
	UntrackedValues int
	UnlinkedAppData []string
}

// IsPet returns true if the report indicates the prefix has untracked state.
// Untracked state includes missing baseline snapshots, untracked registry keys/values,
// and unlinked AppData directories.
//
// Basically, if the said prefix has anything considered 'valuable'
// that you wouldn't want to nuke it. (For the same reason Windows needs a regular reinstallation)
//
// Do you have emotional attachment to your Wine Prefix?
// Don't. It'll give you headaches.
func (d DriftReport) IsPet() bool {
	return !d.HasBaseline || !d.CoreTrusted || !d.HasFragments ||
		d.UntrackedKeys > 0 || d.UntrackedValues > 0 ||
		len(d.UnlinkedAppData) > 0
}

func (d DriftReport) Reasons() []string {
	var reasons []string
	if !d.HasBaseline {
		reasons = append(reasons, "no core hives for this prefix (compose has not run here; if this pool predates Support/Prefixes/Core, run cellar migrate-core)")
	} else if !d.CoreTrusted {
		reasons = append(reasons, "core has no provenance, so it is not known to be what a rebuild would produce (run cellar capture, or compose --rebuild)")
	}
	if !d.HasFragments {
		// compose --rebuild re-runs wineboot and seeds fragments; it does not
		// replay the baseline. With no fragments, a rebuild restores nothing.
		reasons = append(reasons, "no registry fragments for its apps, so compose --rebuild restores none of this")
	}
	if d.UntrackedKeys > 0 || d.UntrackedValues > 0 {
		reasons = append(reasons, fmt.Sprintf("%d keys and %d values written outside a session since the last compose, which no fold will ever capture",
			d.UntrackedKeys, d.UntrackedValues))
	}
	if len(d.UnlinkedAppData) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d AppData directories not externalized", len(d.UnlinkedAppData)))
	}
	return reasons
}

// InspectDrift compares a live prefix against its compose baseline, declared
// app registry fragments, and externalized AppData directories to detect
// untracked ("pet") state that --rebuild would destroy.
func InspectDrift(cfh CellarFH, m Manifest, prefixDir string) DriftReport {
	var report DriftReport
	prefixName := filepath.Base(prefixDir)

	if !FileExists(ComposeStampPath(prefixDir)) && !FileExists(LegacyComposeStampPath(prefixDir)) {
		report.HasFragments = fragmentsExist(cfh, m)
		report.UnlinkedAppData = scanUnlinkedAppData(prefixDir)
		return report
	}

	var sysFrags, usrFrags []string
	for _, app := range m.Apps {
		if app.Name == "" {
			continue
		}
		regDir := filepath.Join(cfh.SupportApplicationsRegistries, app.Name)
		if f := filepath.Join(regDir, "System.reg"); FileExists(f) {
			sysFrags = append(sysFrags, f)
		}
		if f := filepath.Join(regDir, "User.reg"); FileExists(f) {
			usrFrags = append(usrFrags, f)
		}
	}

	// A whole-prefix capture describes state just as an app fragment does.
	for _, h := range []struct {
		name  string
		scope *[]string
	}{
		{"System.reg", &sysFrags},
		{"User.reg", &usrFrags},
	} {
		if f := filepath.Join(cfh.SupportPrefixesRegistries, prefixName, h.name); FileExists(f) {
			*h.scope = append(*h.scope, f)
		}
	}

	sysBase := resolveBaselineHive(cfh, prefixName, "system")
	usrBase := resolveBaselineHive(cfh, prefixName, "user")
	if sysBase == "" || usrBase == "" {
		report.UnlinkedAppData = scanUnlinkedAppData(prefixDir)
		return report
	}
	report.HasBaseline = true
	report.CoreTrusted = CoreTrusted(cfh, prefixName)
	report.HasFragments = len(sysFrags)+len(usrFrags) > 0

	sysKeys, sysVals := countHiveDrift(sysBase, filepath.Join(prefixDir, "system.reg"), sysFrags, "HKLM")
	usrKeys, usrVals := countHiveDrift(usrBase, filepath.Join(prefixDir, "user.reg"), usrFrags, "HKCU")

	report.UntrackedKeys = sysKeys + usrKeys
	report.UntrackedValues = sysVals + usrVals
	report.UnlinkedAppData = scanUnlinkedAppData(prefixDir)
	return report
}

func resolveBaselineHive(cfh CellarFH, prefixName, hiveName string) string {
	p := cfh.CoreHive(prefixName, hiveName)
	if FileExists(p) {
		return p
	}
	return ""
}

func countHiveDrift(basePath, livePath string, fragPaths []string, rootSpec string) (keys, values int) {
	if !FileExists(livePath) {
		return 0, 0
	}
	expected, err := registry.ParseFile(basePath)
	if err != nil {
		return 0, 0
	}
	live, err := registry.ParseFile(livePath)
	if err != nil {
		return 0, 0
	}

	// Build expected state = clean compose baseline + all declared app fragments.
	if roots, err := registry.ParseRoots([]string{rootSpec}); err == nil {
		for _, fp := range fragPaths {
			if frag, err := registry.ParseFile(fp); err == nil {
				expected = registry.Seed(frag, expected, roots, roots[0].Scope)
			}
		}
	}

	// Anything remaining in (live - expected) after DefaultIgnores is untracked state.
	stats := registry.Absorb(expected, live, registry.New(), registry.DefaultIgnores)
	return stats.KeysAdded + stats.KeysRemoved, stats.Values
}

var ignoredAppDataDirs = map[string]bool{
	"microsoft":     true,
	"package cache": true,
	"packages":      true,
	"temp":          true,
	"wine":          true,
}

func scanUnlinkedAppData(prefixDir string) []string {
	var unlinked []string

	scanDir := func(dir, label string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if ignoredAppDataDirs[strings.ToLower(name)] {
				continue
			}
			info, err := os.Lstat(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
				unlinked = append(unlinked, label+"/"+name)
			}
		}
	}

	usersDir := filepath.Join(prefixDir, "drive_c/users")
	if entries, err := os.ReadDir(usersDir); err == nil {
		for _, u := range entries {
			if !u.IsDir() {
				continue
			}
			uname := u.Name()
			if strings.EqualFold(uname, "Public") || strings.EqualFold(uname, "default") {
				continue
			}
			uDir := filepath.Join(usersDir, uname)
			scanDir(filepath.Join(uDir, "AppData/Local"), "Local")
			scanDir(filepath.Join(uDir, "AppData/Roaming"), "Roaming")
		}
	}

	scanDir(filepath.Join(prefixDir, "drive_c/ProgramData"), "ProgramData")
	slices.Sort(unlinked)
	return unlinked
}

// fragmentsExist reports whether any declared app has a registry fragment yet.
func fragmentsExist(cfh CellarFH, m Manifest) bool {
	if FileExists(filepath.Join(cfh.SupportPrefixesRegistries, m.Prefix, "System.reg")) ||
		FileExists(filepath.Join(cfh.SupportPrefixesRegistries, m.Prefix, "User.reg")) {
		return true
	}
	for _, app := range m.Apps {
		if app.Name == "" {
			continue
		}
		if FileExists(filepath.Join(cfh.RegistryDir(app.Name), "System.reg")) ||
			FileExists(filepath.Join(cfh.RegistryDir(app.Name), "User.reg")) {
			return true
		}
	}
	return false
}

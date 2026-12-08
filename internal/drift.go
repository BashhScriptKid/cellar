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
	UntrackedKeys   int
	UntrackedValues int
	UnlinkedAppData []string
	// State that exists in drive_c and not in the pool, so a rebuild would take
	// it away without a word.
	UnexternalizedProfile []string
	UnexternalizedCache   []string
	Anomalies             []string
	// ProfileIssues describe a shared persona that cannot do its job: missing,
	// empty, or claiming a directory the prefix already extracted itself.
	ProfileIssues []string
	LooseDLLs     []string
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
	// A trusted core plus zero drift means a rebuild reproduces the prefix, with
	// or without fragments: capture exists to drive drift to zero, and counting
	// fragments separately made a pristine prefix look like a pet.
	return !d.HasBaseline || !d.CoreTrusted ||
		d.UntrackedKeys > 0 || d.UntrackedValues > 0 || len(d.ProfileIssues) > 0 ||
		len(d.UnlinkedAppData) > 0 || len(d.UnexternalizedProfile) > 0 ||
		len(d.UnexternalizedCache) > 0 || len(d.Anomalies) > 0
}

func (d DriftReport) Reasons() []string {
	var reasons []string
	if !d.HasBaseline {
		reasons = append(reasons, "no core hives for this prefix (compose has not run here; if this pool predates Support/Prefixes/Core, run cellar migrate-core)")
	} else if !d.CoreTrusted {
		reasons = append(reasons, "core has no provenance, so it is not known to be what a rebuild would produce (run cellar capture, or compose --rebuild)")
	}
	if d.UntrackedKeys > 0 || d.UntrackedValues > 0 {
		reasons = append(reasons, fmt.Sprintf("%d keys and %d values written outside a session since the last compose, which no fold will ever capture",
			d.UntrackedKeys, d.UntrackedValues))
	}
	// Name them: a count tells you something is wrong, the names tell you what.
	for _, group := range []struct {
		what  string
		items []string
		hint  string
	}{
		{"AppData directories", d.UnlinkedAppData, "migrate-appdata"},
		{"profile directories", d.UnexternalizedProfile, "adopt"},
		{"cache directories", d.UnexternalizedCache, "adopt"},
		{"unclaimed drive_c paths", d.Anomalies, "adopt"},
	} {
		if len(group.items) == 0 {
			continue
		}
		shown := group.items
		suffix := ""
		if len(shown) > 3 {
			shown = shown[:3]
			suffix = fmt.Sprintf(", and %d more", len(group.items)-3)
		}
		reasons = append(reasons, fmt.Sprintf("%d %s still in the prefix: %s%s (run cellar %s)",
			len(group.items), group.what, strings.Join(shown, ", "), suffix, group.hint))
	}
	// Reported but not a blocker: the pool records no file baseline, so there is
	// no way to tell an installer's DLL from one a component install put there.
	// Saying "pet" for all of them would make --force routine, which is worse.
	for _, issue := range d.ProfileIssues {
		reasons = append(reasons, issue)
	}
	if len(d.LooseDLLs) > 0 {
		shown := d.LooseDLLs
		suffix := ""
		if len(shown) > 3 {
			shown = shown[:3]
			suffix = fmt.Sprintf(", and %d more", len(d.LooseDLLs)-3)
		}
		reasons = append(reasons, fmt.Sprintf("%d native DLLs not in the runner or the pool: %s%s (informational: no file baseline exists to tell them from a component install)",
			len(d.LooseDLLs), strings.Join(shown, ", "), suffix))
	}
	return reasons
}

// InspectDrift compares a live prefix against its compose baseline, declared
// app registry fragments, and externalized AppData directories to detect
// untracked ("pet") state that --rebuild would destroy.
func InspectDrift(cfh CellarFH, m Manifest, prefixDir string) DriftReport {
	var report DriftReport
	prefixName := filepath.Base(prefixDir)

	scan := func() {
		report.UnlinkedAppData = scanUnlinkedAppData(prefixDir)
		report.UnexternalizedProfile = scanUnexternalizedProfile(prefixDir)
		report.UnexternalizedCache = scanUnexternalizedCache(prefixDir)
		report.Anomalies = scanAnomalies(prefixDir)
		report.ProfileIssues = scanProfileIssues(cfh, m, prefixDir)
		report.LooseDLLs = scanLooseDLLs(cfh, m, prefixDir)
	}

	if !FileExists(ComposeStampPath(prefixDir)) && !FileExists(LegacyComposeStampPath(prefixDir)) {
		scan()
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
		scan()
		return report
	}
	report.HasBaseline = true
	report.CoreTrusted = CoreTrusted(cfh, prefixName)

	sysKeys, sysVals := countHiveDrift(sysBase, filepath.Join(prefixDir, "system.reg"), sysFrags, "HKLM")
	usrKeys, usrVals := countHiveDrift(usrBase, filepath.Join(prefixDir, "user.reg"), usrFrags, "HKCU")

	report.UntrackedKeys = sysKeys + usrKeys
	report.UntrackedValues = sysVals + usrVals
	scan()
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
			scanDir(filepath.Join(uDir, "AppData/LocalLow"), "LocalLow")
			scanDir(filepath.Join(uDir, "AppData/Roaming"), "Roaming")
		}
	}

	scanDir(filepath.Join(prefixDir, "drive_c/ProgramData"), "ProgramData")
	slices.Sort(unlinked)
	return unlinked
}

// scanUnexternalizedProfile finds non-empty home directories that are still real
// directories inside the prefix: what Profile would move.
func scanUnexternalizedProfile(prefixDir string) []string {
	var found []string
	usersDir := filepath.Join(prefixDir, "drive_c/users")
	users, err := os.ReadDir(usersDir)
	if err != nil {
		return nil
	}
	for _, u := range users {
		if !u.IsDir() || IsTemplateProfile(u.Name()) {
			continue
		}
		home := filepath.Join(usersDir, u.Name())
		entries, err := os.ReadDir(home)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || IsProfileSkip(e.Name()) {
				continue
			}
			path := filepath.Join(home, e.Name())
			info, err := os.Lstat(path)
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			// Nothing in it, or nothing but wineboot's scaffolding: not state.
			if !HasContent(path) {
				continue
			}
			found = append(found, filepath.ToSlash(filepath.Join(u.Name(), e.Name())))
		}
	}
	slices.Sort(found)
	return found
}

// scanUnexternalizedCache finds disposable state still living in the prefix: the
// temp directories and the installer cache.
func scanUnexternalizedCache(prefixDir string) []string {
	var found []string
	check := func(rel string) {
		path := filepath.Join(prefixDir, "drive_c", rel)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return
		}
		if !HasContent(path) {
			return
		}
		found = append(found, filepath.ToSlash(rel))
	}

	check("windows/temp")
	check("windows/Installer")

	usersDir := filepath.Join(prefixDir, "drive_c/users")
	if users, err := os.ReadDir(usersDir); err == nil {
		for _, u := range users {
			if !u.IsDir() || IsTemplateProfile(u.Name()) {
				continue
			}
			check(filepath.Join("users", u.Name(), "Temp"))
			check(filepath.Join("users", u.Name(), "AppData", "Local", "Temp"))
		}
	}
	slices.Sort(found)
	return found
}

// scanAnomalies reports what no rule claims, from the walker Anomalies moves.
func scanAnomalies(prefixDir string) []string {
	return PendingAnomalyPaths(prefixDir)
}

// scanLooseDLLs finds native DLLs sitting in system32/syswow64 that the runner
// does not ship and the pool does not hold: an installer put them there, and a
// rebuild would drop them.
func scanLooseDLLs(cfh CellarFH, m Manifest, prefixDir string) []string {
	known := map[string]struct{}{}
	addRunner := func(dir string) {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			known[strings.ToLower(d.Name())] = struct{}{}
			return nil
		})
	}
	if m.Runner != "" {
		runnerDir := ResolvePath(cfh, m.Runner)
		for _, sub := range []string{"lib/wine", "lib64/wine", "lib32/wine"} {
			entries, err := os.ReadDir(filepath.Join(runnerDir, sub))
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() {
					addRunner(filepath.Join(runnerDir, sub, e.Name()))
				}
			}
		}
	}

	var loose []string
	for _, sub := range []string{"system32", "syswow64"} {
		dir := filepath.Join(prefixDir, "drive_c/windows", sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".dll") {
				continue
			}
			info, err := os.Lstat(filepath.Join(dir, e.Name()))
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if _, ok := known[strings.ToLower(e.Name())]; ok {
				continue
			}
			if IsWineStubDLL(filepath.Join(dir, e.Name())) {
				continue
			}
			loose = append(loose, sub+"/"+e.Name())
		}
	}
	slices.Sort(loose)
	return loose
}

// scanProfileIssues checks the shared persona a prefix names: a persona with
// nothing in it presents nothing, and a persona that claims a directory the
// prefix extracted itself is two homes for one path — compose refuses it, so
// verify has to say it first.
func scanProfileIssues(cfh CellarFH, m Manifest, prefixDir string) []string {
	if m.Profile == "" {
		return nil
	}
	root := cfh.SharedProfileDir(m.Profile)
	if _, err := os.Stat(root); err != nil {
		return []string{fmt.Sprintf("profile %q does not exist (%s): nothing will be presented", m.Profile, root)}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return []string{fmt.Sprintf("profile %q cannot be read: %v", m.Profile, err)}
	}

	var issues []string
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		empty, emptyErr := DirIsEmpty(filepath.Join(root, e.Name()))
		if emptyErr != nil || empty {
			continue
		}
		// A prefix-local extraction of a directory the persona also presents.
		if users, err := os.ReadDir(filepath.Join(prefixDir, "drive_c/users")); err == nil {
			for _, u := range users {
				if !u.IsDir() {
					continue
				}
				ownDir := filepath.Join(cfh.ProfileDir(filepath.Base(prefixDir)), u.Name(), e.Name())
				if FileExists(ownDir) {
					issues = append(issues, fmt.Sprintf(
						"profile %q presents %s but this prefix also has its own (%s): compose will refuse until one is removed",
						m.Profile, e.Name(), ownDir))
				}
			}
		}
	}
	return issues
}

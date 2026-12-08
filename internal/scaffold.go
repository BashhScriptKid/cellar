package internal

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

// The name lists in this file are shared between the migration passes and the
// drift check. They were duplicated once — drift believed a prefix was clean
// while migrate was still finding state — and the duplication is what made
// verify disagree with compose.

// ProfileSkipDirs are the directories inside a user's home that belong to
// another rule or to Wine itself. Everything else that is non-empty is profile
// state.
var ProfileSkipDirs = map[string]struct{}{
	"appdata":          {},
	"temp":             {},
	"application data": {},
	"local settings":   {},
	"my documents":     {},
	"my music":         {},
	"my pictures":      {},
	"my videos":        {},
	"nethood":          {},
	"printhood":        {},
	"recent":           {},
	"sendto":           {},
	"start menu":       {},
	"templates":        {},
	"cookies":          {},
	"userdata":         {},
}

// IsProfileSkip reports whether a home directory name is somebody else's state.
func IsProfileSkip(name string) bool {
	_, skip := ProfileSkipDirs[strings.ToLower(name)]
	return skip
}

// IsTemplateProfile reports the Windows accounts that hold shared or template
// profiles rather than a home a prefix runs as. Public is not one of them: it is
// a real shared home and its Documents are state.
func IsTemplateProfile(name string) bool {
	switch strings.ToLower(name) {
	case "all users", "default", "default user":
		return true
	}
	return false
}

// ScaffoldDirs are the drive_c paths a healthy prefix is made of. They are
// containers: swept through rather than moved, because their contents are either
// handled by another rule or are Wine's own regenerated files.
var ScaffoldDirs = map[string]struct{}{
	"windows/system32":      {},
	"windows/syswow64":      {},
	"windows/Fonts":         {},
	"windows/Installer":     {},
	"windows/temp":          {},
	"windows/assembly":      {},
	"windows/Microsoft.NET": {},
	"windows/winsxs":        {},
	"windows/monochrome":    {},
	"windows/Resources":     {},
	"Program Files":         {},
	"Program Files (x86)":   {},
	"ProgramData":           {},
	"users":                 {},
}

// ScaffoldNoise are files Wine or Windows recreate on every boot, or shell
// bookkeeping nobody misses. Sweeping them into Anomalies would be noise, and
// moving NTUSER.DAT would break the user hive.
var ScaffoldNoise = map[string]struct{}{
	"desktop.ini":     {},
	"thumbs.db":       {},
	".ds_store":       {},
	"win.ini":         {},
	"system.ini":      {},
	"wininit.ini":     {},
	"ntuser.dat":      {},
	"ntuser.dat.log":  {},
	"ntuser.dat.log1": {},
	"ntuser.dat.log2": {},
	"ntuser.ini":      {},
	"userdef.reg":     {},
	"user.reg":        {},
	"system.reg":      {},
	"boot.reg":        {},
}

// ScaffoldContainers are the directories a sweep descends into: they hold a mix
// of rules and Wine files. Everything else in ScaffoldDirs is terminal — its
// contents are either another rule's business (Program Files, ProgramData,
// system32, Fonts) or Wine's own, so a sweep does not look inside at all.
var ScaffoldContainers = map[string]struct{}{
	"windows": {},
	"users":   {},
}

// IsScaffoldDir reports whether a sweep should not move this directory.
func IsScaffoldDir(rel string) bool {
	if _, ok := ScaffoldDirs[filepath.ToSlash(rel)]; ok {
		return true
	}
	return IsScaffoldContainer(rel)
}

// IsScaffoldContainer reports whether a sweep descends into this directory.
func IsScaffoldContainer(rel string) bool {
	rel = filepath.ToSlash(rel)
	if _, ok := ScaffoldContainers[rel]; ok {
		return true
	}
	return isUserContainer(rel)
}

// IsScaffoldNoise reports whether a drive_c file is Wine's own or shell litter.
func IsScaffoldNoise(name string) bool {
	_, noise := ScaffoldNoise[strings.ToLower(name)]
	return noise
}

// isUserContainer reports the per-user directories that hold a home rather than
// being an anomaly in themselves.
func isUserContainer(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 0 || !strings.EqualFold(parts[0], "users") {
		return false
	}
	// users/<user> is a container; users/<user>/AppData only to reach the three
	// buckets; the buckets themselves are terminal (AppData owns them).
	switch len(parts) {
	case 2:
		return true
	case 3:
		return strings.EqualFold(parts[2], "AppData")
	}
	return false
}

// CachePaths are the drive_c locations Windows (and Wine) keep disposable state
// in, relative to drive_c. Cache externalises them, compose links them back, and
// drift looks for the ones still living in the prefix.
func CachePaths(wineUser string) []string {
	if wineUser == "" {
		return []string{"windows/temp", "windows/Installer"}
	}
	return []string{
		"windows/temp",
		"windows/Installer",
		filepath.Join("users", wineUser, "Temp"),
		filepath.Join("users", wineUser, "AppData", "Local", "Temp"),
	}
}

// DirIsEmpty reports whether a directory holds nothing at all.
func DirIsEmpty(dir string) (bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	if err != nil {
		if err.Error() == "EOF" {
			return true, nil
		}
		return false, nil
	}
	return len(names) == 0, nil
}

// PendingAnomalyPaths lists the drive_c paths no other rule claims, at the
// highest unclaimed boundary: a whole rogue directory is one entry, not every
// file inside it. Anomalies moves them; drift counts them; both agree because
// they call this.
func PendingAnomalyPaths(prefixDir string) []string {
	driveC := filepath.Join(prefixDir, "drive_c")
	var pending []string

	var walk func(rel string)
	walk = func(rel string) {
		dir := driveC
		if rel != "" {
			dir = filepath.Join(driveC, rel)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			childRel := entry.Name()
			if rel != "" {
				childRel = filepath.Join(rel, entry.Name())
			}
			if entry.Type()&os.ModeSymlink != 0 {
				continue // already somebody's rule
			}
			if !entry.IsDir() && IsScaffoldNoise(entry.Name()) {
				continue
			}
			// Inside a user's home, a non-skip directory is Profile's business and
			// a skip directory is Wine's or Cache's: neither is an anomaly.
			if entry.IsDir() && isUserHome(rel) && IsProfileSkip(entry.Name()) {
				continue
			}
			if entry.IsDir() && isUserHome(rel) && !IsProfileSkip(entry.Name()) {
				continue // Profile claims it; moving it here would hide it from Profile
			}
			// windows/ is Wine's and the component installers': its directories and
			// binaries are regenerated on demand, and moving them would leave the
			// prefix full of links to files wineboot is about to write again. A
			// configuration file there is the one thing worth keeping.
			if strings.EqualFold(rel, "windows") {
				if !entry.IsDir() && isWindowsConfigFile(entry.Name()) {
					pending = append(pending, filepath.ToSlash(childRel))
				}
				continue
			}
			if entry.IsDir() && IsScaffoldContainer(childRel) {
				walk(childRel)
				continue
			}
			if entry.IsDir() && IsScaffoldDir(childRel) {
				continue // terminal: another rule owns what is inside
			}
			pending = append(pending, filepath.ToSlash(childRel))
		}
	}
	walk("")
	return pending
}

// IsWineStubDLL reports whether a DLL in system32/syswow64 is one of Wine's fake
// PE placeholders, written by wineboot for builtins the runner implements in
// unix libraries. They are not native payloads and must not read as drift.
func IsWineStubDLL(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	header := buf[:n]
	return bytes.Contains(header, []byte("Wine placeholder DLL")) ||
		bytes.Contains(header, []byte("Wine builtin DLL"))
}

// isUserHome reports users/<user> — the directory whose children are profile
// state or Wine's junctions.
func isUserHome(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	return len(parts) == 2 && strings.EqualFold(parts[0], "users")
}

// windowsConfigExts are the extensions of files under windows/ that an app writes
// and Wine does not: settings, licences, keys. Everything else there is Wine's.
var windowsConfigExts = map[string]struct{}{
	".ini": {}, ".cfg": {}, ".conf": {}, ".dat": {}, ".properties": {},
	".json": {}, ".xml": {}, ".lic": {}, ".key": {},
}

// No ".txt": that is what installers write their logs to (dd_SetupUtility.txt),
// and a log is the one thing in windows/ that really is disposable.

func isWindowsConfigFile(name string) bool {
	_, ok := windowsConfigExts[strings.ToLower(filepath.Ext(name))]
	return ok
}

// ShellLitter are the files Windows and Wine drop into any directory a user
// browses: a folder's last-window-state, a thumbnail cache. A directory holding
// only these is empty for every purpose Cellar has.
var ShellLitter = map[string]struct{}{
	"desktop.ini": {},
	"thumbs.db":   {},
	".ds_store":   {},
}

// HasContent reports whether anything was put in dir: a file or a symlink, at any
// depth. Litter does not count, and neither does a tree of empty directories.
//
// wineboot gives every shell folder an empty subdirectory — Pictures/Screenshots —
// so "not empty" is the wrong question. Without this, a freshly composed prefix
// reports its own scaffolding as state that a rebuild would destroy, and every
// rebuild refuses.
func HasContent(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if _, litter := ShellLitter[strings.ToLower(e.Name())]; litter {
			continue
		}
		if e.IsDir() {
			if HasContent(filepath.Join(dir, e.Name())) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

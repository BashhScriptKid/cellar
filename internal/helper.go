package internal

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// TODO: Migrate these helpers to somewhere better

var InvalidChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// Helpers, this might belong somewhere else idk

func IsWinePrefix(dir string) bool {
	reg, err1 := os.Stat(filepath.Join(dir, "system.reg"))
	drv, err2 := os.Stat(filepath.Join(dir, "drive_c"))
	return err1 == nil && !reg.IsDir() && err2 == nil && drv.IsDir()
}

// Extracts a prefix name from either a plain name or a filesystem path.
func NameFromArg(arg string) (string, error) {
	if !strings.Contains(arg, "/") {
		return arg, nil
	}
	resolved, err := ResolveCanonical(arg)
	if err != nil {
		return "", err
	}
	return filepath.Base(resolved), nil
}

// ReplaceSymlink atomically replaces a symlink without following it (like `ln -sfn`).
// Shared by compose and migrate: both repoint links and neither may write through
// the old target.
func replaceSymlink(target, linkPath string) error {
	tmp := linkPath + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, linkPath)
}

// ResolvePath returns p as-is if absolute, or joins it under cfh.Root.
func ResolvePath(cfh CellarFH, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(cfh.Root, p)
}

// Returns a sorted, deduplicated list of all prefix names
// found in either cfh.Manifests (*.toml) or cfh.Prefixes (dirs with system.reg).
func AllPrefixNames(cfh CellarFH) ([]string, error) {
	seen := map[string]bool{}

	if entries, err := os.ReadDir(cfh.Manifests); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".toml") {
				seen[strings.TrimSuffix(e.Name(), ".toml")] = true
			}
		}
	}

	if entries, err := os.ReadDir(cfh.Prefixes); err == nil {
		for _, e := range entries {
			if e.IsDir() && IsWinePrefix(filepath.Join(cfh.Prefixes, e.Name())) {
				seen[e.Name()] = true
			}
		}
	}

	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// Verifies that an external binary (such as rsync or wine) is in PATH.
func RequireCmd(name string) error {
	if _, err := exec.LookPath(name); err != nil {
		return fmt.Errorf("missing required command: %s", name)
	}
	return nil
}

// ResolveCanonical behaves like `readlink -m`, resolving existing path segments
// even when the final leaf does not exist yet.
func ResolveCanonical(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return abs, nil
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}

func DirApparentSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func EnsureEmptyOrAbsent(dest string) error {
	info, err := os.Lstat(dest)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("destination exists and is not a directory: %s", dest)
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("destination exists and is not empty: %s", dest)
	}
	return nil
}

// is 'target' a subpath of 'base'?
func SubPath(base, target string) (string, bool) {
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func DetectWineArch(dir string) string {
	if f, err := os.Open(filepath.Join(dir, "system.reg")); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if val, ok := strings.CutPrefix(sc.Text(), "#arch="); ok {
				return strings.TrimSpace(val)
			}
		}

		// let sc.Err() fall through the return
		_ = sc.Err()
	}
	if st, err := os.Stat(filepath.Join(dir, "drive_c/windows/syswow64")); err == nil && st.IsDir() {
		return "win64"
	}
	return "win32"
}

func GetDefaultWineRuntime(sysDir string) string {
	entries, err := os.ReadDir(filepath.Join(sysDir, "Wine"))
	if err != nil {
		return ""
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 0 {
		return ""
	}
	sort.Strings(dirs)
	return filepath.ToSlash(filepath.Join("System/Wine", dirs[len(dirs)-1]))
}

func DetectDLLComponent(cfh CellarFH, dir, kind, dll string) string {
	probe := filepath.Join(dir, "drive_c/windows/system32", dll)
	target, ok := ResolveSymlinkTarget(probe)
	if !ok {
		return ""
	}
	rel, ok := SubPath(filepath.Join(cfh.System, kind), target)
	if !ok {
		return ""
	}
	ver := strings.SplitN(rel, "/", 2)[0]
	return filepath.ToSlash(filepath.Join("System", kind, ver))
}

func FormatHumanSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%dB", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"K", "M", "G", "T", "P"}
	if exp >= len(suffixes) {
		exp = len(suffixes) - 1
	}
	return fmt.Sprintf("%.1f%s", float64(bytes)/float64(div), suffixes[exp])
}

func FileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func DirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func HasFileWithExts(dir string, exts ...string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && slices.Contains(exts, strings.ToLower(filepath.Ext(e.Name()))) {
			return true
		}
	}
	return false
}

func DirHasMSI(dir string) bool {
	if HasFileWithExts(dir, ".msi") {
		return true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && HasFileWithExts(filepath.Join(dir, e.Name()), ".msi") {
			return true
		}
	}
	return false
}

func ResolveSymlinkTarget(link string) (string, bool) {
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 { // Error or file is not a symlink
		return "", false
	}
	target, err := filepath.EvalSymlinks(link)
	return target, err == nil
}

func ReplaceSymlink(target, linkPath string) error {
	tmp := linkPath + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, linkPath)
}

func DetectFonts(cfh CellarFH, dir string) []string {
	entries, err := os.ReadDir(filepath.Join(dir, "drive_c/windows/Fonts"))
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var fonts []string
	for _, e := range entries {
		tgt, ok := ResolveSymlinkTarget(filepath.Join(dir, "drive_c/windows/Fonts", e.Name()))
		if !ok {
			continue
		}
		rel, ok := SubPath(filepath.Join(cfh.System, "Fonts"), tgt)
		if !ok {
			continue
		}
		set := strings.SplitN(rel, "/", 2)[0]
		if !seen[set] {
			seen[set] = true
			fonts = append(fonts, "System/Fonts/"+set)
		}
	}
	return fonts
}

func DetectApps(cfh CellarFH, dir string) []ManifestApp {
	seen := map[string]bool{}
	var apps []ManifestApp

	add := func(name, rel string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		tgt := filepath.Join(cfh.Root, rel)
		pf := false
		if pfTgt, ok := ResolveSymlinkTarget(filepath.Join(dir, "drive_c/Program Files", name)); ok {
			if realTgt, err := filepath.EvalSymlinks(tgt); err == nil && pfTgt == realTgt {
				pf = true
			}
		}
		apps = append(apps, ManifestApp{
			Name:         name,
			Path:         filepath.ToSlash(rel),
			Exe:          inferExe(tgt, name),
			ProgramFiles: pf,
		})
	}

	// a) .compose.lock
	if data, err := os.ReadFile(filepath.Join(dir, ".compose.lock")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if list, ok := strings.CutPrefix(line, "apps="); ok {
				for _, name := range strings.Fields(list) {
					add(name, "Applications/"+name)
				}
			}
		}
	}

	// b) drive_c/* and c) drive_c/Program Files/*
	for _, sub := range []string{"drive_c", "drive_c/Program Files"} {
		entries, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range entries {
			tgt, ok := ResolveSymlinkTarget(filepath.Join(dir, sub, e.Name()))
			if !ok {
				continue
			}
			if _, ok := SubPath(cfh.Applications, tgt); ok {
				if rel, ok := SubPath(cfh.Root, tgt); ok {
					add(e.Name(), rel)
				}
			}
		}
	}

	// d) legacy dosdevices/d:
	if tgt, ok := ResolveSymlinkTarget(filepath.Join(dir, "dosdevices/d:")); ok {
		if _, ok := SubPath(cfh.Applications, tgt); ok {
			base := filepath.Base(tgt)
			add(base, "Applications/"+base)
		}
	}

	return apps
}

func inferExe(dir, app string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return app + ".exe"
	}
	var exes []string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".exe") {
			if strings.EqualFold(e.Name(), app+".exe") {
				return e.Name()
			}
			exes = append(exes, e.Name())
		}
	}
	if len(exes) == 1 {
		return exes[0]
	}
	return app + ".exe"
}

func EnsureDir(dir string, dryRun bool) error {
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ mkdir -p %s\n", dir)
		return nil
	}
	return os.MkdirAll(dir, 0o755)
}

func IsExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

func FindWinetricks(cfh CellarFH) string {
	if env := os.Getenv("WINETRICKS"); env != "" {
		return env
	}
	bundled := filepath.Join(cfh.System, "Winetricks/20260125/winetricks")
	if IsExecutable(bundled) {
		return bundled
	}
	if p, err := exec.LookPath("winetricks"); err == nil {
		return p
	}
	return ""
}

func ResolveComposeUser(manifestUser string) string {
	if manifestUser != "" {
		return manifestUser
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if env := os.Getenv("USER"); env != "" {
		return env
	}
	return ""
}

func LinkTarget(target, linkPath string, dryRun bool) error {
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ ln -sfn %s %s\n", target, linkPath)
		return nil
	}
	return ReplaceSymlink(target, linkPath)
}

func LinkAppData(cfh CellarFH, relTarget, linkPath string, dryRun bool) error {
	tgt := filepath.Join(cfh.SupportApplications, relTarget)
	if err := EnsureDir(tgt, dryRun); err != nil {
		return err
	}
	if err := EnsureDir(filepath.Dir(linkPath), dryRun); err != nil {
		return err
	}
	return LinkTarget(tgt, linkPath, dryRun)
}

func RunWineEnv(prefix, arch, bin string, args ...string) error {
	cmd := exec.Command(bin, args...)
	env := append(os.Environ(), "WINEPREFIX="+prefix)
	if arch != "" {
		env = append(env, "WINEARCH="+arch)
	}
	cmd.Env = env
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

var mountSizeRx = regexp.MustCompile(`^[0-9]+[kKmMgG]?$`)

func ValidMountSize(s string) bool {
	return mountSizeRx.MatchString(s)
}

func CopyFileOverwrite(src, dst string, dryRun bool) error {
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ cp -a %s %s\n", src, dst)
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func DetectAppData(cfh CellarFH, dir string) []ManifestAppData {
	byApp := map[string]*ManifestAppData{}
	var order []string

	note := func(app string) *ManifestAppData {
		if entry, ok := byApp[app]; ok {
			return entry
		}
		entry := &ManifestAppData{App: app}
		byApp[app] = entry
		order = append(order, app)
		return entry
	}

	scan := func(folder, scope string) {
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			tgt, ok := ResolveSymlinkTarget(filepath.Join(folder, e.Name()))
			if !ok {
				continue
			}
			rel, ok := SubPath(cfh.SupportApplications, tgt)
			if !ok {
				continue
			}
			entry := note(e.Name())
			switch scope {
			case "local":
				entry.Local = rel
			case "roaming":
				entry.Roaming = rel
			case "program_data":
				entry.ProgramData = rel
			}
		}
	}

	users, _ := os.ReadDir(filepath.Join(dir, "drive_c/users"))
	for _, u := range users {
		if u.IsDir() {
			uDir := filepath.Join(dir, "drive_c/users", u.Name())
			scan(filepath.Join(uDir, "AppData/Local"), "local")
			scan(filepath.Join(uDir, "AppData/Roaming"), "roaming")
		}
	}
	scan(filepath.Join(dir, "drive_c/ProgramData"), "program_data")

	out := make([]ManifestAppData, 0, len(order))
	for _, app := range order {
		out = append(out, *byApp[app])
	}
	return out
}

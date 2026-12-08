package internal

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

func IsWinePrefix(dir string) bool {
	reg, err1 := os.Stat(filepath.Join(dir, "system.reg"))
	drv, err2 := os.Stat(filepath.Join(dir, "drive_c"))
	return err1 == nil && !reg.IsDir() && err2 == nil && drv.IsDir()
}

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

func ResolvePath(cfh CellarFH, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(cfh.Root, p)
}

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

func DetectWineArch(dir string) string {
	if f, err := os.Open(filepath.Join(dir, "system.reg")); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if val, ok := strings.CutPrefix(sc.Text(), "#arch="); ok {
				return strings.TrimSpace(val)
			}
		}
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
		apps = append(apps, ManifestApp{
			Name:   name,
			Path:   filepath.ToSlash(rel),
			Exe:    inferExe(tgt, name),
			Parent: detectAppParent(dir, name, tgt),
		})
	}

	if stamp, err := ReadComposeStamp(dir); err == nil {
		for _, name := range stamp.Apps {
			add(name, "Applications/"+name)
		}
	}

	for _, sub := range []string{"drive_c", "drive_c/Program Files", "drive_c/Program Files (x86)"} {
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

	if tgt, ok := ResolveSymlinkTarget(filepath.Join(dir, "dosdevices/d:")); ok {
		if _, ok := SubPath(cfh.Applications, tgt); ok {
			base := filepath.Base(tgt)
			add(base, "Applications/"+base)
		}
	}

	return apps
}

// detectAppParent reports which drive_c directory the payload is linked into, so
// compose knows where to link it back. "." is the drive root: apps that install
// to C:\Games\ or their own vendor directory.
func detectAppParent(prefixDir, name, target string) string {
	candidates := []string{"Program Files", "Program Files (x86)", "."}
	for _, parent := range candidates {
		linkPath := filepath.Join(prefixDir, "drive_c", parent, name)
		if linked, ok := ResolveSymlinkTarget(linkPath); ok && linked == target {
			return parent
		}
	}
	return ""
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

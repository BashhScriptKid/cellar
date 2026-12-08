package verify

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"

	"Cellar/internal"

	"Cellar/internal/registry"
)

var validBridgeAliasRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func verifyPrefix(cfh internal.CellarFH, name, conf, prefix string, deep bool) (warnings, failures int) {
	pWarn := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "verify: WARN %s: "+format+"\n", append([]any{name}, args...)...)
		warnings++
	}
	pFail := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "verify: FAIL %s: "+format+"\n", append([]any{name}, args...)...)
		failures++
	}

	m, err := internal.LoadManifest(conf)
	if err != nil {
		pFail("manifest failed to load: %v", err)
		return warnings, failures
	}

	if m.Prefix == "" {
		pWarn("PREFIX unset (compose uses the manifest name)")
	} else if m.Prefix != name {
		pWarn("PREFIX=%s (manifest is %s)", m.Prefix, name)
	}

	switch m.Arch {
	case "win32", "win64":
	case "":
		pWarn("ARCH unset (compose defaults win64)")
	default:
		pFail("invalid ARCH: %s", m.Arch)
	}

	if m.Runner == "" {
		pFail("RUNNER unset")
	} else {
		runnerDir := cfh.ResolvePoolPath(m.Runner)
		wineBin := filepath.Join(runnerDir, "bin/wine")
		if st, err := os.Stat(wineBin); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			pFail("wine not executable: %s", wineBin)
		}
		serverBin := filepath.Join(runnerDir, "bin/wineserver")
		if st, err := os.Stat(serverBin); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			pWarn("wineserver not executable: %s", serverBin)
		}
		if _, ok := internal.SubPath(cfh.Root, runnerDir); !ok {
			pWarn("runner outside %s; hidden by run sandbox", cfh.Root)
		}
	}

	prefixOK := false
	if st, err := os.Lstat(prefix); err != nil {
		pWarn("prefix not composed: %s", prefix)
	} else {
		if st.Mode()&os.ModeSymlink != 0 {
			pWarn("prefix path is a symlink: %s", prefix)
		}
		hasReg := internal.FileExists(filepath.Join(prefix, "system.reg"))
		hasDriveC := internal.DirExists(filepath.Join(prefix, "drive_c"))
		if !hasReg {
			pFail("missing system.reg")
		}
		if !hasDriveC {
			pFail("missing drive_c")
		}
		prefixOK = hasReg && hasDriveC
	}

	// A capture that does not parse would be seeded into the prefix by the next
	// compose, or silently ignored here — either way it fails late. Catch it now.
	for _, hive := range []string{"System", "User"} {
		frag := filepath.Join(cfh.SupportPrefixesRegistries, name, hive+".reg")
		if !internal.FileExists(frag) {
			continue
		}
		if _, err := registry.ParseFile(frag); err != nil {
			pFail("prefix fragment %s.reg does not parse: %v", hive, err)
		}
	}

	// A fragment under Applications/Registries/ is replayed only for an app the
	// manifest declares. One left behind by a session whose app is no longer
	// declared describes state nothing will restore, and it says nothing about
	// that: the next rebuild drops it in silence.
	declared := map[string]bool{}
	for _, app := range m.Apps {
		declared[app.Name] = true
	}
	if entries, err := os.ReadDir(cfh.SupportApplicationsRegistries); err == nil {
		var orphans []string
		for _, e := range entries {
			if !e.IsDir() || declared[e.Name()] {
				continue
			}
			orphans = append(orphans, e.Name())
		}
		if len(orphans) > 0 {
			pWarn("%d registry fragments belong to apps this manifest does not declare, so compose will not replay them: %s",
				len(orphans), strings.Join(orphans, ", "))
		}
	}

	// Cores used to live in Support/Cache/Base, which is meant to be deletable.
	if prefixOK {
		for _, hive := range []string{"system", "user"} {
			if internal.FileExists(cfh.LegacyCoreHive(name, hive)) && !internal.FileExists(cfh.CoreHive(name, hive)) {
				pWarn("legacy core in Support/Cache/Base (%s.reg); run cellar migrate-core", hive)
			}
		}
	}

	// A prefix whose registry has moved beyond its compose baseline is a pet:
	// --rebuild reproduces compose output, and nothing else.
	if prefixOK {
		if drift := internal.InspectDrift(cfh, m, prefix); drift.IsPet() {
			for _, reason := range drift.Reasons() {
				pWarn("%s", reason)
			}
		}
	}

	for _, app := range m.Apps {
		if app.Name == "" || app.Path == "" || app.Exe == "" {
			pFail("bad APPS entry: %+v", app)
			continue
		}
		appSrc := cfh.ResolvePoolPath(app.Path)
		if !internal.DirExists(appSrc) {
			pFail("app source missing: %s", app.Path)
		} else if !internal.FileExists(filepath.Join(appSrc, app.Exe)) {
			pWarn("app exe missing: %s/%s", app.Path, app.Exe)
		}
		if !strings.HasPrefix(app.Path, "Applications/") {
			pWarn("app is outside Applications: %s", app.Path)
		}
		if app.ProgramFiles && prefixOK {
			appLink := filepath.Join(prefix, "drive_c/Program Files", app.Name)
			if st, err := os.Lstat(appLink); err != nil || st.Mode()&os.ModeSymlink == 0 {
				pWarn("Program Files link missing: %s (run compose --refresh)", app.Name)
			} else if _, err := os.Stat(appLink); err != nil {
				pFail("Program Files link dangling: %s", app.Name)
			}
		}
	}

	for _, spec := range []struct{ label, rel string }{
		{"DXVK", m.DXVK},
		{"VKD3D", m.VKD3D},
		{"VCXX", m.VCXX},
	} {
		if spec.rel == "" {
			continue
		}
		d := cfh.ResolvePoolPath(spec.rel)
		if !internal.DirExists(d) {
			pFail("%s source missing: %s", spec.label, spec.rel)
			continue
		}
		foundDLL := false
		for _, sub := range []string{"x64", "x86"} {
			if internal.HasFileWithExts(filepath.Join(d, sub), ".dll") {
				foundDLL = true
			}
		}
		if !foundDLL {
			pWarn("%s has no DLLs under x64/x86: %s", spec.label, spec.rel)
		}
	}

	components := []struct {
		name    string
		relPath string
	}{
		{"MONO", m.Mono},
		{"GECKO", m.Gecko},
		{"DOTNET", m.Dotnet},
	}
	for _, comp := range components {
		if comp.relPath == "" {
			continue
		}
		componentDir := cfh.ResolvePoolPath(comp.relPath)
		if !internal.DirExists(componentDir) {
			pFail("%s source missing: %s", comp.name, comp.relPath)
			continue
		}
		verbListPath := filepath.Join(componentDir, "winetricks.verb")
		if rawVerbs, err := os.ReadFile(verbListPath); err == nil {
			verifyWinetricksRecipe(comp.name, comp.relPath, componentDir, string(rawVerbs), pWarn)
		} else if !internal.DirHasMSI(componentDir) {
			pWarn("%s has no MSI files: %s", comp.name, comp.relPath)
		}
	}

	for _, rel := range m.Fonts {
		if rel == "" {
			continue
		}
		d := cfh.ResolvePoolPath(rel)
		if !internal.DirExists(d) {
			pFail("FONTS source missing: %s", rel)
			continue
		}
		if !internal.HasFileWithExts(d, ".ttf", ".otf") {
			pWarn("FONTS set has no TTF/OTF files: %s", rel)
		}
	}

	wineUser := m.WineUser
	if wineUser == "" {
		if u, err := user.Current(); err == nil && u.Username != "" {
			wineUser = u.Username
		} else {
			wineUser = os.Getenv("USER")
		}
	}
	userDir := filepath.Join(prefix, "drive_c/users", wineUser)
	if prefixOK && !internal.DirExists(userDir) {
		pWarn("user dir missing: %s", userDir)
	}

	for _, ad := range m.AppData {
		if ad.App == "" {
			pFail("bad APPDATA entry: %+v", ad)
			continue
		}
		scopes := []struct {
			scope, rel, link, bucket string
		}{
			{"Local", ad.Local, filepath.Join(userDir, "AppData/Local", ad.App), "Internal/"},
			{"Roaming", ad.Roaming, filepath.Join(userDir, "AppData/Roaming", ad.App), "Private/"},
			{"ProgramData", ad.ProgramData, filepath.Join(prefix, "drive_c/ProgramData", ad.App), "Public/"},
		}
		for _, sc := range scopes {
			if sc.rel == "" {
				continue
			}
			target := filepath.Clean(filepath.Join(cfh.SupportApplications, sc.rel))
			if _, ok := internal.SubPath(cfh.SupportApplications, target); !ok {
				pFail("APPDATA target escapes Support: %s", sc.rel)
				continue
			}
			if !strings.HasPrefix(sc.rel, sc.bucket) {
				pWarn("APPDATA bucket mismatch: $%s -> %s", sc.scope, sc.rel)
			}
			if _, err := os.Lstat(target); err != nil {
				pWarn("APPDATA target missing: %s (run migrate-appdata or compose --refresh)", sc.rel)
			}
			if prefixOK {
				if st, err := os.Lstat(sc.link); err == nil && st.Mode()&os.ModeSymlink != 0 {
					if _, err := os.Stat(sc.link); err != nil {
						raw, _ := os.Readlink(sc.link)
						pFail("APPDATA link dangling: %s/%s -> %s", sc.scope, ad.App, raw)
					} else {
						got, _ := filepath.EvalSymlinks(sc.link)
						want, err := filepath.EvalSymlinks(target)
						if err != nil {
							want = target
						}
						if got != want {
							pFail("APPDATA link points elsewhere: %s/%s -> %s", sc.scope, ad.App, got)
						}
					}
				} else if err == nil {
					pWarn("APPDATA not externalised: %s/%s (run migrate-appdata)", sc.scope, ad.App)
				} else {
					pWarn("APPDATA link missing: %s/%s (run compose --refresh)", sc.scope, ad.App)
				}
			}
		}
	}

	if m.HomeBind == "" {
		pWarn("HOME_BIND unset (run will fail)")
	} else if _, err := os.Lstat(m.HomeBind); err != nil {
		pFail("HOME_BIND missing: %s", m.HomeBind)
	}

	if m.Launcher != "" {
		if strings.Contains(m.Launcher, "/") {
			if st, err := os.Stat(m.Launcher); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
				pFail("launcher not executable: %s", m.Launcher)
			}
		} else if _, err := exec.LookPath(m.Launcher); err != nil {
			pFail("launcher not found: %s", m.Launcher)
		}
	}

	for alias, host := range m.Bridges {
		if !validBridgeAliasRe.MatchString(alias) {
			pFail("invalid bridge alias: %s", alias)
		}
		if host == "" {
			pFail("bridge host empty for alias: %s", alias)
		} else if !internal.DirExists(host) {
			pWarn("bridge host missing: %s", host)
		}
	}

	if deep && internal.DirExists(prefix) {
		_ = filepath.WalkDir(prefix, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type()&os.ModeSymlink != 0 {
				if _, sErr := os.Stat(path); sErr != nil {
					pWarn("dangling symlink: %s", path)
				}
			}
			return nil
		})
	}

	if warnings == 0 && failures == 0 {
		fmt.Fprintf(os.Stderr, "verify: %s: ok\n", name)
	}
	return warnings, failures
}

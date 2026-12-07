package run

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"Cellar/internal"
)

func execLauncher(launcher string, args []string, dryRun bool) error {
	bin := launcher
	if !strings.Contains(launcher, "/") {
		resolved, err := exec.LookPath(launcher)
		if err != nil {
			return fmt.Errorf("launcher not found: %s", launcher)
		}
		bin = resolved
	}
	if info, err := os.Stat(bin); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return fmt.Errorf("launcher not executable: %s", launcher)
	}
	if dryRun {
		fmt.Printf("+ %s %s\n", bin, strings.Join(args, " "))
		return nil
	}
	return runPassthrough(bin, args)
}

func resolveRunTarget(m internal.Manifest, appArg string) (winPath, sessionKey string, err error) {
	isExplicitPath := strings.HasPrefix(appArg, "/") || (len(appArg) >= 2 && appArg[1] == ':')

	if isExplicitPath {
		winPath = appArg
		base := filepath.Base(strings.ReplaceAll(appArg, `\`, "/"))
		sessionKey = strings.TrimSuffix(base, filepath.Ext(base))
	} else {
		targetApp := appArg
		if targetApp == "" && len(m.Apps) > 0 {
			targetApp = m.Apps[0].Name
		}

		var found *internal.ManifestApp
		var names []string
		for i := range m.Apps {
			names = append(names, m.Apps[i].Name)
			if m.Apps[i].Name == targetApp {
				found = &m.Apps[i]
			}
		}
		if found == nil {
			return "", "", fmt.Errorf("unknown app %q (have: %s)", targetApp, strings.Join(names, ", "))
		}

		if found.ProgramFiles {
			winPath = fmt.Sprintf(`C:\Program Files\%s\%s`, found.Name, found.Exe)
		} else {
			rel := found.Path
			if idx := strings.IndexByte(rel, '/'); idx != -1 {
				rel = rel[idx+1:]
			}
			relWin := strings.ReplaceAll(rel, "/", `\`)
			letter := strings.ToUpper(m.AppDrive)
			if letter == "" {
				letter = "D"
			}
			winPath = fmt.Sprintf(`%s:\%s\%s`, letter, relWin, found.Exe)
		}
		sessionKey = found.Name
	}

	if sessionKey == "" {
		sessionKey = "default"
	}
	sessionKey = internal.InvalidChars.ReplaceAllString(sessionKey, "_")
	return winPath, sessionKey, nil
}

func buildDLLOverrides(m internal.Manifest) string {
	if existing := os.Getenv("WINEDLLOVERRIDES"); existing != "" {
		return existing
	}
	var overrides []string
	if m.DXVK != "" {
		overrides = append(overrides, "d3d9", "d3d10core", "d3d11", "dxgi")
	}
	if m.VKD3D != "" {
		overrides = append(overrides, "d3d12")
	}
	if m.VCXX != "" {
		overrides = append(overrides, "msvcp140", "vcruntime140", "concrt140")
	}
	if len(overrides) == 0 {
		return ""
	}
	var b strings.Builder
	for _, o := range overrides {
		b.WriteString(o)
		b.WriteString("=n;")
	}
	return b.String()
}

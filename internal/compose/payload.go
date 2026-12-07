package compose

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"Cellar/internal"
)

func installRuntimePayloads(cfh internal.CellarFH, prefix string, m internal.Manifest, wineBin, wineServer, winetricks string, dryRun bool) error {
	winSys32 := filepath.Join(prefix, "drive_c/windows/system32")
	winSys64 := filepath.Join(prefix, "drive_c/windows/syswow64")

	for _, rel := range []string{m.DXVK, m.VKD3D, m.VCXX} {
		if rel == "" {
			continue
		}
		d := internal.ResolvePath(cfh, rel)
		if err := injectDLLs(filepath.Join(d, "x64"), winSys32, dryRun); err != nil {
			return err
		}
		if err := injectDLLs(filepath.Join(d, "x86"), winSys64, dryRun); err != nil {
			return err
		}
	}

	for _, fset := range m.Fonts {
		if fset != "" {
			if err := injectFonts(internal.ResolvePath(cfh, fset), filepath.Join(prefix, "drive_c/windows/Fonts"), dryRun); err != nil {
				return err
			}
		}
	}

	components := []struct {
		label string
		rel   string
	}{
		{"MONO", m.Mono},
		{"GECKO", m.Gecko},
		{"DOTNET", m.Dotnet},
	}
	for _, c := range components {
		if c.rel != "" {
			if err := installComponent(internal.ResolvePath(cfh, c.rel), c.label, prefix, m.Arch, wineBin, wineServer, winetricks, dryRun); err != nil {
				return err
			}
		}
	}
	return nil
}

func injectDLLs(srcDir, dstDir string, dryRun bool) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "compose: WARN component source missing: %s\n", srcDir)
		return nil
	}
	if err := internal.EnsureDir(dstDir, dryRun); err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".dll") {
			if err := internal.LinkTarget(filepath.Join(srcDir, e.Name()), filepath.Join(dstDir, e.Name()), dryRun); err != nil {
				return err
			}
		}
	}
	return nil
}

func injectFonts(srcDir, dstDir string, dryRun bool) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "compose: WARN fonts source missing: %s\n", srcDir)
		return nil
	}
	if err := internal.EnsureDir(dstDir, dryRun); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext == ".ttf" || ext == ".otf" {
			if err := internal.LinkTarget(filepath.Join(srcDir, e.Name()), filepath.Join(dstDir, e.Name()), dryRun); err != nil {
				return err
			}
		}
	}
	return nil
}

func installComponent(srcDir, label, prefix, arch, wineBin, wineServer, winetricks string, dryRun bool) error {
	st, err := os.Stat(srcDir)
	if err != nil || !st.IsDir() {
		fmt.Fprintf(os.Stderr, "compose: WARN %s source missing: %s\n", label, srcDir)
		return nil
	}
	verbFile := filepath.Join(srcDir, "winetricks.verb")
	if vst, err := os.Stat(verbFile); err == nil && !vst.IsDir() {
		return installWinetricks(srcDir, verbFile, label, prefix, arch, wineBin, wineServer, winetricks, dryRun)
	}
	return installMSI(srcDir, prefix, arch, wineBin, dryRun)
}

func installMSI(srcDir, prefix, arch, wineBin string, dryRun bool) error {
	var msis []string
	_ = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(srcDir, path)
		depth := len(strings.Split(rel, string(os.PathSeparator)))
		if d.IsDir() && depth >= 2 {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".msi") {
			msis = append(msis, path)
		}
		return nil
	})
	slices.Sort(msis)

	found := false
	for _, msi := range msis {
		if arch == "win32" && strings.Contains(msi, "x86_64") {
			continue
		}
		found = true
		fmt.Fprintf(os.Stderr, "compose: installing %s\n", filepath.Base(msi))
		if dryRun {
			fmt.Fprintf(os.Stderr, "+ WINEPREFIX=%s %s msiexec /i %s /qn\n", prefix, wineBin, msi)
		} else if err := internal.RunWineEnv(prefix, "", wineBin, "msiexec", "/i", msi, "/qn"); err != nil {
			return fmt.Errorf("msiexec %s failed: %w", filepath.Base(msi), err)
		}
	}
	if !found {
		fmt.Fprintf(os.Stderr, "compose: WARN no .msi found in %s\n", srcDir)
	}
	return nil
}

func installWinetricks(srcDir, verbFile, label, prefix, arch, wineBin, wineServer, winetricks string, dryRun bool) error {
	raw, err := os.ReadFile(verbFile)
	if err != nil {
		return err
	}
	var verbs []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			verbs = append(verbs, line)
		}
	}
	if len(verbs) == 0 {
		fmt.Fprintf(os.Stderr, "compose: WARN %s: no verbs in %s\n", label, verbFile)
		return nil
	}
	if !internal.IsExecutable(winetricks) {
		return fmt.Errorf("%s: winetricks not found", label)
	}

	fmt.Fprintf(os.Stderr, "compose: winetricks: %s (cache=%s)\n", strings.Join(verbs, " "), srcDir)
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ WINEPREFIX=%s WINETRICKS_CACHE=<tmp> WINE=%s %s -q %s\n",
			prefix, wineBin, winetricks, strings.Join(verbs, " "))
		return nil
	}

	cacheDir, err := os.MkdirTemp("", "cellar-winetricks-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cacheDir)

	// Populate temp WINETRICKS_CACHE from depth-2 cached files in srcDir
	_ = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return nil
		}
		parts := strings.Split(rel, string(os.PathSeparator))
		if d.IsDir() && len(parts) >= 2 {
			return filepath.SkipDir
		}
		if !d.IsDir() && len(parts) == 2 {
			dst := filepath.Join(cacheDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				_ = internal.CopyFileOverwrite(path, dst, false)
			}
		}
		return nil
	})

	args := append([]string{"-q"}, verbs...)
	cmd := exec.Command(winetricks, args...)
	cmd.Env = append(os.Environ(),
		"WINEPREFIX="+prefix,
		"WINEARCH="+arch,
		"WINETRICKS_CACHE="+cacheDir,
		"WINE="+wineBin,
		"WINESERVER="+wineServer,
	)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: winetricks failed: %w", label, err)
	}
	return nil
}

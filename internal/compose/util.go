package compose

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"

	"Cellar/internal"
)

func findWinetricks(cfh internal.CellarFH) string {
	if env := os.Getenv("WINETRICKS"); env != "" {
		return env
	}
	bundled := filepath.Join(cfh.System, "Winetricks/20260125/winetricks")
	if internal.IsExecutable(bundled) {
		return bundled
	}
	if p, err := exec.LookPath("winetricks"); err == nil {
		return p
	}
	return ""
}

func resolveComposeUser(manifestUser string) string {
	if manifestUser != "" {
		return manifestUser
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if env := os.Getenv("USER"); env != "" {
		return env
	}
	return "bashh"
}

func linkTarget(target, linkPath string, dryRun bool) error {
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ ln -sfn %s %s\n", target, linkPath)
		return nil
	}
	return internal.ReplaceSymlink(target, linkPath)
}

func linkAppData(cfh internal.CellarFH, relTarget, linkPath string, dryRun bool) error {
	tgt := filepath.Join(cfh.SupportApplications, relTarget)
	if err := internal.EnsureDir(tgt, dryRun); err != nil {
		return err
	}
	if err := internal.EnsureDir(filepath.Dir(linkPath), dryRun); err != nil {
		return err
	}
	return linkTarget(tgt, linkPath, dryRun)
}

func runWineEnv(prefix, arch, bin string, args ...string) error {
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

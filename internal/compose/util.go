package compose

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"time"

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

// runWineBootstrap runs wineboot while a prefix is being created, with the two
// prompts that make a compose interactive turned off.
//
// Wine asks whether to download Wine Mono and Wine Gecko the first time a prefix
// boots, and asks with a GUI dialog — on a machine with no one watching it is a
// compose that never returns. WINEDLLOVERRIDES=mscoree,mshtml= is Wine's own
// documented way to say no, and compose installs Mono and Gecko from System/Mono
// and System/Gecko when the manifest asks for them, so nothing is lost.
//
// DISPLAY is cleared as well: a bootstrap step has no window to show, and a
// dialog should be impossible rather than merely declined.
func runWineBootstrap(prefix, arch, bin string, args ...string) error {
	// A bootstrapping wineboot has been seen to sit in
	// `rundll32 setupapi,InstallHinfSection` forever. Nothing about that is
	// recoverable from here, but a compose that hangs with no output is worse than
	// one that fails: the timeout is what turns the first into the second.
	timeout := 15 * time.Minute
	if raw := os.Getenv("CELLAR_BOOTSTRAP_TIMEOUT"); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			timeout = parsed
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...)
	env := append(os.Environ(),
		"WINEPREFIX="+prefix,
		"WINEDLLOVERRIDES=mscoree,mshtml=",
		"DISPLAY=",
	)
	if arch != "" {
		env = append(env, "WINEARCH="+arch)
	}
	cmd.Env = env
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("%s did not finish within %s (set CELLAR_BOOTSTRAP_TIMEOUT to change it); the prefix is incomplete, so compose --rebuild %s",
				filepath.Base(bin), timeout, filepath.Base(prefix))
		}
		return err
	}
	return nil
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

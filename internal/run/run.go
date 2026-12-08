package run

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"Cellar/internal"
)

type Options struct {
	Name      string
	App       string
	Args      []string
	DryRun    bool
	NoOverlay bool
	// Discard runs the target without folding its registry changes anywhere: the
	// session is a tool, not an app. The prefix still gets its overlay, so what the
	// tool starts cannot reach the prefix on disk.
	Discard bool
}

// ExitError carries a non-zero exit code from a child process (wine, launcher, or unshare).
type ExitError struct {
	Code int
}

func (e ExitError) Error() string {
	return fmt.Sprintf("process exited with status %d", e.Code)
}

// Run launches a composed prefix inside a filesystem-only bwrap sandbox,
// optionally isolating writes in a RAM-backed overlayfs and folding registry diffs.
func Run(cfh internal.CellarFH, opts Options) error {
	if opts.Name == "" {
		return fmt.Errorf("missing prefix name")
	}

	m, err := internal.LoadManifestByArg(cfh, opts.Name)
	if err != nil {
		return err
	}

	prefix := filepath.Join(cfh.Prefixes, m.Prefix)
	if st, err := os.Stat(prefix); err != nil || !st.IsDir() {
		return fmt.Errorf("prefix missing; run: compose %s", m.Prefix)
	}

	runnerDir := internal.ResolvePath(cfh, m.Runner)
	wineBin := filepath.Join(runnerDir, "bin/wine")
	wineServer := filepath.Join(runnerDir, "bin/wineserver")

	_ = os.Setenv("CELLAR_ACTIVE", "1")
	_ = os.Setenv("CELLAR_WINE", wineBin)

	// External launcher handoff when no explicit app/path was requested
	if m.Launcher != "" && (opts.App == "" || strings.HasPrefix(opts.App, "-")) {
		launcherArgs := opts.Args
		if opts.App != "" && opts.App != "--" {
			launcherArgs = append([]string{opts.App}, launcherArgs...)
		}
		return execLauncher(m.Launcher, launcherArgs, opts.DryRun)
	}

	if info, err := os.Stat(wineBin); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return fmt.Errorf("wine missing or not executable: %s", wineBin)
	}

	winPath, sessionKey, err := resolveRunTarget(m, opts.App)
	if err != nil {
		return err
	}

	useOverlay := !opts.NoOverlay
	if _, err := exec.LookPath("unshare"); err != nil {
		useOverlay = false
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
		_ = os.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	}

	runDir := filepath.Join(runtimeDir, "cellar")
	sessDir := filepath.Join(runDir, m.Prefix, sessionKey)
	lockPath := filepath.Join(runDir, fmt.Sprintf("%s.%s.lock", m.Prefix, sessionKey))
	baseSys := cfh.CoreHive(m.Prefix, "system")
	baseUsr := cfh.CoreHive(m.Prefix, "user")
	fragDir := filepath.Join(cfh.SupportApplications, "Registries", sessionKey)
	if opts.Discard {
		// Nothing to fold: point the fold at a directory that is deleted below.
		fragDir = filepath.Join(sessDir, "discard")
	}

	ramSize := os.Getenv("CELLAR_SESSION_RAM")
	if ramSize == "" {
		ramSize = "256M"
	}
	if !validMountSize(ramSize) {
		return fmt.Errorf("CELLAR_SESSION_RAM=%q is not a size like 256M or 1G", ramSize)
	}

	prefixBind := prefix
	if useOverlay {
		prefixBind = filepath.Join(sessDir, "mnt")
	}

	bwrapArgs, err := buildBwrapArgs(cfh, m, prefix, prefixBind, wineBin, wineServer, winPath, opts.Args, opts.DryRun)
	if err != nil {
		return err
	}

	if opts.DryRun {
		if useOverlay {
			fmt.Fprintf(os.Stderr, "+ unshare -rm [tmpfs size=%s -> %s, overlay lower=%s, absorb -> %s]\n", ramSize, sessDir, prefix, fragDir)
		} else {
			fmt.Fprintln(os.Stderr, "+ (no overlay: session is NOT stateless, nothing is folded)")
		}
		fmt.Printf("+ %s\n", strings.Join(bwrapArgs, " "))
		return nil
	}

	if !useOverlay {
		fmt.Fprintf(os.Stderr, "run: --no-overlay / no unshare: this session is not stateless and the\n     registry will not be folded into %s\n", fragDir)
		return runPassthrough(bwrapArgs[0], bwrapArgs[1:])
	}

	if err := os.MkdirAll(filepath.Join(runDir, m.Prefix), 0o755); err != nil {
		return err
	}

	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open session lock %s: %w", lockPath, err)
	}
	defer lockFile.Close()

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("session already active: %s/%s", m.Prefix, sessionKey)
	}
	defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()

	// Baseline snapshot = compose's snapshot; fall back to live prefix for older prefixes.
	// A discarding session needs no baseline, and a prefix without a core should not
	// stop a tool from running.
	if opts.Discard {
		baseSys, baseUsr = "", ""
	} else {
		if err := copyFileIfMissing(filepath.Join(prefix, "system.reg"), baseSys); err != nil {
			return err
		}
		if err := copyFileIfMissing(filepath.Join(prefix, "user.reg"), baseUsr); err != nil {
			return err
		}
	}

	return runOverlayNamespace(sessDir, prefix, baseSys, baseUsr, fragDir, ramSize, bwrapArgs)
}

func copyFileIfMissing(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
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

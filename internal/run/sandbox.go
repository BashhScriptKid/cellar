package run

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"Cellar/internal"
	"Cellar/internal/registry"
)

func selfExecutable() string {
	return internal.SelfExecutable()
}

// sandboxVisibleSelf returns a path to the cellar binary that survives the
// sandbox's tmpfs mounts over /tmp and /home.
//
// The runtime directory is bound into the sandbox already, so a copy there is the
// cheapest place that is guaranteed to be visible. Copied once per process.
var (
	visibleSelfOnce sync.Once
	visibleSelfPath string
)

func sandboxVisibleSelf() string {
	self := selfExecutable()
	if !strings.HasPrefix(self, "/tmp/") && !strings.HasPrefix(self, "/home/") {
		return self
	}
	visibleSelfOnce.Do(func() {
		base := os.Getenv("XDG_RUNTIME_DIR")
		if base == "" {
			base = filepath.Join(os.TempDir(), fmt.Sprintf("cellar-%d", os.Getuid()))
		}
		dir := filepath.Join(base, "cellar", "bin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			visibleSelfPath = self
			return
		}
		copyPath := filepath.Join(dir, "cellar-session")
		if err := internal.CopyFileOverwrite(self, copyPath, false); err != nil {
			visibleSelfPath = self
			return
		}
		if err := os.Chmod(copyPath, 0o755); err != nil {
			visibleSelfPath = self
			return
		}
		visibleSelfPath = copyPath
	})
	if visibleSelfPath == "" {
		return self
	}
	return visibleSelfPath
}

func buildBwrapArgs(cfh internal.CellarFH, m internal.Manifest, prefix, prefixBind, wineBin, wineServer, winPath string, extraArgs []string, dryRun bool) ([]string, error) {
	homeBind := m.HomeBind
	if homeBind == "" {
		homeBind = cfh.User
	}

	// bwrap refuses a bind whose source is missing, so the pool is laid down first:
	// a pool that has not composed anything yet is still allowed to run a tool.
	if !dryRun {
		if err := internal.EnsurePoolDirs(cfh); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(homeBind, 0o755); err != nil {
			return nil, err
		}
	}

	args := []string{
		"bwrap",
		"--unshare-user",
		"--unshare-pid",
		"--die-with-parent",
		"--new-session",
		"--ro-bind", "/", "/",
		"--tmpfs", "/home",
		"--tmpfs", "/tmp",
		"--bind", homeBind, "/Windows/User",
		"--ro-bind", cfh.System, cfh.System,
		"--bind", cfh.Applications, cfh.Applications,
		"--bind", cfh.Support, cfh.Support,
		"--bind", prefixBind, prefix,
	}

	for _, sock := range []string{"/tmp/.X11-unix", "/tmp/.ICE-unix"} {
		if _, err := os.Stat(sock); err == nil {
			args = append(args, "--bind", sock, sock)
		}
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		if st, err := os.Stat(xdg); err == nil && st.IsDir() {
			args = append(args, "--bind", xdg, xdg)
		}
	}

	aliases := make([]string, 0, len(m.Bridges))
	for alias := range m.Bridges {
		aliases = append(aliases, alias)
	}
	slices.Sort(aliases)

	for _, alias := range aliases {
		host := m.Bridges[alias]
		if alias == "" || host == "" {
			continue
		}
		target := filepath.Join(cfh.Root, "Unix", alias)
		if !dryRun {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, fmt.Errorf("create bridge mountpoint %s: %w", target, err)
			}
		}
		args = append(args, "--bind", host, target)
	}

	// [mounts] are bridges scoped to this prefix: the alias lives in the pool, so
	// a drive letter can point at it and stay valid inside and outside a session.
	mountAliases := make([]string, 0, len(m.Mounts))
	for alias := range m.Mounts {
		mountAliases = append(mountAliases, alias)
	}
	slices.Sort(mountAliases)
	for _, alias := range mountAliases {
		host := m.Mounts[alias]
		if alias == "" || host == "" {
			continue
		}
		target := filepath.Join(cfh.MountsDir(m.Prefix), alias)
		if !dryRun {
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return nil, fmt.Errorf("create mountpoint %s: %w", target, err)
			}
			// The pool path is normally a symlink to host; bwrap mounts over the
			// link, so replace it with a real directory first.
			if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
				if err := os.Remove(target); err != nil {
					return nil, err
				}
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, err
			}
		}
		args = append(args, "--bind", host, target)
	}

	args = append(args,
		"--proc", "/proc",
		"--dev-bind", "/dev", "/dev",
		"--setenv", "WINEPREFIX", prefix,
		"--setenv", "HOME", "/Windows/User",
	)

	if ovr := buildDLLOverrides(m); ovr != "" {
		args = append(args, "--setenv", "WINEDLLOVERRIDES", ovr)
	}
	for _, envKey := range []string{"DISPLAY", "WAYLAND_DISPLAY", "PULSE_SERVER"} {
		if val := os.Getenv(envKey); val != "" {
			args = append(args, "--setenv", envKey, val)
		}
	}

	// Re-exec cellar inside the sandbox to run Wine and wait for wineserver -w.
	// The sandbox replaces /tmp and /home with empty tmpfs, so a binary that lives
	// there (a build in a temp dir, or ~/.local/bin) is not visible inside it: the
	// re-exec would fail with ENOENT after the prefix had already been mounted.
	args = append(args, sandboxVisibleSelf(), "__wine-flush", wineBin, wineServer, winPath)
	args = append(args, extraArgs...)
	return args, nil
}

// FlushWine runs inside the bwrap sandbox, executes the Windows target via Wine,
// and waits for wineserver to flush registry hives to disk before sandbox teardown.
func FlushWine(args []string) error {
	if len(args) < 3 {
		return fmt.Errorf("__wine-flush: expected <wineBin> <wineServer> <winPath> [args...]")
	}
	wineBin, wineServer, winPath := args[0], args[1], args[2]
	wineArgs := append([]string{winPath}, args[3:]...)

	runErr := runPassthrough(wineBin, wineArgs)
	_ = runPassthrough(wineServer, []string{"-w"})
	return runErr
}

func runOverlayNamespace(sessDir, prefix, baseSys, baseUsr, fragDir, ramSize string, bwrapArgs []string) error {
	cmdArgs := append([]string{
		"-rm",
		selfExecutable(),
		"__mount-session",
		sessDir, prefix, baseSys, baseUsr, fragDir, ramSize,
	}, bwrapArgs...)

	err := runPassthrough("unshare", cmdArgs)
	_ = os.Remove(sessDir) // mountpoint is empty once the namespace exits
	return err
}

// MountSession executes inside the unshared user+mount namespace (`unshare -rm`).
// It mounts a RAM-backed tmpfs + overlayfs over prefix, runs bwrap, and folds
// any registry changes back into fragDir before the namespace tears down.
func MountSession(args []string) error {
	if len(args) < 7 {
		return fmt.Errorf("__mount-session: expected <sessDir> <prefix> <baseSys> <baseUsr> <fragDir> <ramSize> <bwrap...>")
	}
	sessDir, prefix, baseSys, baseUsr, fragDir, ramSize := args[0], args[1], args[2], args[3], args[4], args[5]
	bwrapArgs := args[6:]

	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		return err
	}
	if err := syscall.Mount("tmpfs", sessDir, "tmpfs", 0, "size="+ramSize+",mode=0755"); err != nil {
		return fmt.Errorf("tmpfs mount failed (size=%s): %w", ramSize, err)
	}

	upperDir := filepath.Join(sessDir, "upper")
	workDir := filepath.Join(sessDir, "work")
	mntDir := filepath.Join(sessDir, "mnt")
	for _, d := range []string{upperDir, workDir, mntDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	ovlOpts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,userxattr", prefix, upperDir, workDir)
	if err := syscall.Mount("overlay", mntDir, "overlay", 0, ovlOpts); err != nil {
		return fmt.Errorf("overlay mount failed; refusing a writable session (use --no-overlay for debugging): %w", err)
	}

	runErr := runPassthrough(bwrapArgs[0], bwrapArgs[1:])

	// Fold registry changes into per-app fragments before the mount namespace exits
	hives := []struct {
		base    string
		current string
		frag    string
	}{
		{baseSys, filepath.Join(mntDir, "system.reg"), filepath.Join(fragDir, "System.reg")},
		{baseUsr, filepath.Join(mntDir, "user.reg"), filepath.Join(fragDir, "User.reg")},
	}
	for _, h := range hives {
		if h.base == "" || h.frag == "" {
			continue // a discarding session folds nothing
		}
		if err := absorbHiveInProcess(h.base, h.current, h.frag); err != nil {
			fmt.Fprintf(os.Stderr, "run: WARN registry absorb (%s): %v\n", filepath.Base(h.frag), err)
		}
	}

	return runErr
}

func absorbHiveInProcess(basePath, curPath, fragPath string) error {
	if basePath == "" {
		return nil
	}
	if _, err := os.Stat(basePath); err != nil {
		return nil
	}
	if _, err := os.Stat(curPath); err != nil {
		return nil
	}

	base, err := registry.ParseFile(basePath)
	if err != nil {
		return err
	}
	cur, err := registry.ParseFile(curPath)
	if err != nil {
		return err
	}
	frag, err := registry.ParseFile(fragPath)
	if os.IsNotExist(err) {
		frag = registry.New()
	} else if err != nil {
		return err
	}

	if frag.Arch == "" {
		frag.Arch = cur.Arch
		if frag.Arch == "" {
			frag.Arch = base.Arch
		}
	}

	stats := registry.Absorb(base, cur, frag, registry.DefaultIgnores)
	touched := stats.KeysAdded + stats.KeysRemoved + stats.Values
	if touched > 0 {
		if err := os.MkdirAll(filepath.Dir(fragPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(fragPath, []byte(frag.Dump()), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "%s: +%d keys, -%d keys, %d values (%d noise skipped)\n",
			filepath.Base(fragPath), stats.KeysAdded, stats.KeysRemoved, stats.Values, stats.Ignored)
	}
	return nil
}

func runPassthrough(bin string, args []string) error {
	cmd := exec.Command(bin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return ExitError{Code: exitErr.ExitCode()}
	}
	return err
}

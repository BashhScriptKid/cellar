package migrate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"Cellar/internal"
	"Cellar/internal/registry"
	"strings"
	"time"
)

type CaptureRegistryOptions struct {
	PrefixName string
	PrefixDir  string
	Runner     string // optional relative path under /Windows (e.g. System/Wine/wine-10.0)
	Arch       string // "win64" or "win32" (auto-detected if empty)
	DryRun     bool
}

type CaptureRegistryResult struct {
	SystemFragment string
	UserFragment   string
	KeysCaptured   int
	ValuesCaptured int
}

// CaptureRegistry extracts non-default registry state from an existing prefix into
// Support/Prefixes/Registries/<prefix>/{System,User}.reg so imported prefixes
// can be rebuilt safely without losing untracked state.
func CaptureRegistry(cfh internal.CellarFH, opts CaptureRegistryOptions) (CaptureRegistryResult, error) {
	var res CaptureRegistryResult

	if opts.PrefixName == "" {
		opts.PrefixName = filepath.Base(opts.PrefixDir)
	}
	if opts.Arch == "" {
		opts.Arch = internal.DetectWineArch(opts.PrefixDir)
	}

	sysBase, usrBase, built, cleanup, err := resolveOrBuildBaseline(cfh, opts)
	if err != nil {
		return res, err
	}
	if cleanup != nil {
		defer cleanup()
	}

	// A baseline we had to build is the freshest thing we know about this prefix,
	// so it becomes the core: without one the prefix can never be measured, and
	// for a launcher-managed prefix this is the only way it ever gets one.
	if built && !opts.DryRun {
		if err := installCore(cfh, opts, sysBase, usrBase); err != nil {
			return res, err
		}
	}

	fragDir := filepath.Join(cfh.SupportPrefixesRegistries, opts.PrefixName)
	if !opts.DryRun {
		if err := os.MkdirAll(fragDir, 0o755); err != nil {
			return res, err
		}
	}

	hives := []struct {
		liveName string
		basePath string
		outName  string
		written  *string
	}{
		{"system.reg", sysBase, "System.reg", &res.SystemFragment},
		{"user.reg", usrBase, "User.reg", &res.UserFragment},
	}

	for _, h := range hives {
		livePath := filepath.Join(opts.PrefixDir, h.liveName)
		if !internal.FileExists(livePath) {
			continue
		}

		live, err := registry.ParseFile(livePath)
		if err != nil {
			return res, fmt.Errorf("parse %s: %w", livePath, err)
		}

		base := registry.New()
		if h.basePath != "" && internal.FileExists(h.basePath) {
			if parsed, err := registry.ParseFile(h.basePath); err == nil {
				base = parsed
			}
		}

		frag := registry.New()
		frag.Arch = live.Arch
		if frag.Arch == "" {
			frag.Arch = base.Arch
		}

		stats := registry.Absorb(base, live, frag, registry.DefaultIgnores)
		keys := stats.KeysAdded + stats.KeysRemoved
		if keys == 0 && stats.Values == 0 {
			continue
		}

		outPath := filepath.Join(fragDir, h.outName)
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "+ write %s (+%d keys, %d values)\n", outPath, keys, stats.Values)
		} else {
			if err := os.WriteFile(outPath, []byte(frag.Dump()), 0o644); err != nil {
				return res, err
			}
		}

		*h.written = outPath
		res.KeysCaptured += keys
		res.ValuesCaptured += stats.Values
	}

	return res, nil
}

// resolveOrBuildBaseline locates an existing clean baseline snapshot or generates
// a throwaway wineboot prefix using the same runner/arch so default Wine keys
// are excluded from the captured fragment.
func resolveOrBuildBaseline(cfh internal.CellarFH, opts CaptureRegistryOptions) (sysBase, usrBase string, built bool, cleanup func(), err error) {
	// The core is the reference: Support/Prefixes/Core/<prefix>/{system,user}.reg.
	// A core without provenance is not one — it may be a snapshot of an already
	// drifted prefix — so it is rebuilt from a fresh wineboot and replaced.
	s := cfh.CoreHive(opts.PrefixName, "system")
	u := cfh.CoreHive(opts.PrefixName, "user")
	if internal.FileExists(s) && internal.FileExists(u) {
		if internal.CoreTrusted(cfh, opts.PrefixName) {
			return s, u, false, nil, nil
		}
		if !opts.DryRun {
			fmt.Fprintf(os.Stderr, "capture: %s: core has no provenance; replacing it with a fresh wineboot baseline\n", opts.PrefixName)
		}
	}

	runnerRel := opts.Runner
	if runnerRel == "" {
		runnerRel = internal.GetDefaultWineRuntime(cfh.System)
	}
	if runnerRel == "" || opts.DryRun {
		if opts.DryRun {
			// Without a baseline every key looks non-default; say so rather than
			// printing a number nobody should believe.
			fmt.Fprintln(os.Stderr, "capture: no core and no baseline built in a dry run; the counts below are upper bounds")
		}
		return "", "", false, nil, nil
	}

	wineBin := filepath.Join(internal.ResolvePath(cfh, runnerRel), "bin/wineboot")
	if !internal.IsExecutable(wineBin) {
		return "", "", false, nil, nil
	}

	tmpDir, err := os.MkdirTemp("", "cellar-baseline-*")
	if err != nil {
		return "", "", false, nil, err
	}
	cleanup = func() { _ = os.RemoveAll(tmpDir) }

	cmd := exec.Command(wineBin, "--init")
	cmd.Env = append(os.Environ(),
		"WINEPREFIX="+tmpDir,
		"WINEARCH="+opts.Arch,
		"WINEDLLOVERRIDES=mscoree,mshtml=",
		"DISPLAY=",
	)
	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		cleanup()
		return "", "", false, nil, fmt.Errorf("wineboot baseline failed: %w: %s", runErr, string(out))
	}

	wineserver := filepath.Join(internal.ResolvePath(cfh, runnerRel), "bin/wineserver")
	if internal.IsExecutable(wineserver) {
		ws := exec.Command(wineserver, "-w")
		ws.Env = append(os.Environ(), "WINEPREFIX="+tmpDir)
		_ = ws.Run()
	}

	return filepath.Join(tmpDir, "system.reg"), filepath.Join(tmpDir, "user.reg"), true, cleanup, nil
}

// installCore promotes a throwaway baseline to the prefix's core, with the
// provenance that makes it usable as a reference.
func installCore(cfh internal.CellarFH, opts CaptureRegistryOptions, sysBase, usrBase string) error {
	coreDir := cfh.CoreDir(opts.PrefixName)
	if err := os.MkdirAll(coreDir, 0o755); err != nil {
		return err
	}
	for _, pair := range [][2]string{
		{sysBase, cfh.CoreHive(opts.PrefixName, "system")},
		{usrBase, cfh.CoreHive(opts.PrefixName, "user")},
	} {
		data, err := os.ReadFile(pair[0])
		if err != nil {
			return err
		}
		if err := os.WriteFile(pair[1], data, 0o644); err != nil {
			return err
		}
	}
	runner := opts.Runner
	if runner == "" {
		runner = internal.GetDefaultWineRuntime(cfh.System)
	}
	if err := internal.SaveCoreMeta(cfh, opts.PrefixName, internal.CoreMeta{
		Fresh:    true,
		Runner:   runner,
		Arch:     opts.Arch,
		Wineboot: wineVersionOf(cfh, runner),
		Created:  time.Now(),
	}); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "capture: %s: installed a fresh core at %s\n", opts.PrefixName, coreDir)
	return nil
}

// wineVersionOf records the runtime that produced a core. Best effort.
func wineVersionOf(cfh internal.CellarFH, runnerRel string) string {
	if runnerRel == "" {
		return ""
	}
	out, err := exec.Command(filepath.Join(internal.ResolvePath(cfh, runnerRel), "bin/wine"), "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

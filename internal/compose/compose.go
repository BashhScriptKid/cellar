package compose

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"Cellar/internal"
	"Cellar/internal/registry"

	"Cellar/internal/migrate"
	"Cellar/internal/obfs"
	"github.com/BurntSushi/toml"
)

type Options struct {
	Name    string
	DryRun  bool
	Refresh bool
	Rebuild bool
	Force   bool
}

// Run idempotently materializes a Wine prefix from its TOML manifest.
func Run(cfh internal.CellarFH, opts Options) error {
	if opts.Name == "" {
		return fmt.Errorf("missing prefix name")
	}

	manifestPath, err := internal.ResolveManifestPath(cfh, opts.Name)
	if err != nil {
		return err
	}
	m, err := internal.LoadManifest(manifestPath)
	if err != nil {
		return err
	}
	if m.Prefix == "" {
		m.Prefix = opts.Name
	}
	if m.Arch == "" {
		m.Arch = "win64"
	}
	if m.Runner == "" {
		return fmt.Errorf("runner is required in manifest %s", manifestPath)
	}

	// A dry run changes nothing, including the pool's shape.
	if !opts.DryRun {
		if err := internal.EnsurePoolDirs(cfh); err != nil {
			return err
		}
	}
	prefix := filepath.Join(cfh.Prefixes, m.Prefix)

	// An NT object view of this prefix is a read-only projection of a running
	// wineserver, and compose is about to replace what it projects. Unmount first:
	// writing into a live view would put files inside a directory that vanish when
	// it is unmounted.
	if mountpoint := cfh.NTObjectsDir(m.Prefix); obfs.Mounted(mountpoint) {
		fmt.Fprintf(os.Stderr, "compose: unmounting NT object view at %s (compose replaces what it shows)\n", mountpoint)
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "compose: would unmount %s\n", mountpoint)
		} else {
			if err := obfs.Unmount(mountpoint); err != nil {
				return fmt.Errorf("unmount NT object view: %w", err)
			}
			_ = os.Remove(mountpoint)
		}
	}

	runnerDir := internal.ResolvePath(cfh, m.Runner)
	wineBin := filepath.Join(runnerDir, "bin/wine")
	wineBoot := filepath.Join(runnerDir, "bin/wineboot")
	wineServer := filepath.Join(runnerDir, "bin/wineserver")

	_ = os.Setenv("CELLAR_ACTIVE", "1")
	_ = os.Setenv("CELLAR_WINE", wineBin)

	if _, ok := internal.SubPath(cfh.Root, runnerDir); !ok {
		fmt.Fprintf(os.Stderr, "compose: WARN runner is outside %s; the bwrap sandbox hides /home, so 'run' will not see it\n", cfh.Root)
	}

	if !internal.IsExecutable(wineBin) || !internal.IsExecutable(wineBoot) {
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "compose: WARN wine/wineboot not executable under %s (dry run continues)\n", runnerDir)
		} else {
			return fmt.Errorf("wine/wineboot missing under %s", runnerDir)
		}
	}

	// A core left in the legacy Cache location is moved before anything else, so
	// every later read sees one path. Skipped for --rebuild, which writes a new one.
	if !opts.Rebuild {
		if moved, err := internal.MigrateCore(cfh, m.Prefix, opts.DryRun); err != nil {
			return err
		} else if len(moved) > 0 {
			for _, mv := range moved {
				fmt.Fprintf(os.Stderr, "compose: migrated legacy core: %s\n", mv)
			}
		}
	}

	winetricks := findWinetricks(cfh)
	fmt.Fprintf(os.Stderr, "compose: prefix=%s runner=%s arch=%s\n", prefix, runnerDir, m.Arch)

	// 1. Create or rebuild prefix
	if opts.Rebuild {
		if _, err := os.Lstat(prefix); err == nil {
			// --rebuild re-runs wineboot and seeds fragments; it does not replay
			// the baseline. State that no fragment describes is gone for good, so
			// it has to be a decision rather than a consequence.
			if !opts.Force {
				if drift := internal.InspectDrift(cfh, m, prefix); drift.IsPet() {
					return fmt.Errorf("refusing to --rebuild %s: %s\n  pass --force to discard it, or fold this state into a fragment first",
						m.Prefix, strings.Join(drift.Reasons(), "; "))
				}
			}
			fmt.Fprintf(os.Stderr, "compose: --rebuild: removing %s\n", prefix)
			if opts.DryRun {
				fmt.Fprintf(os.Stderr, "+ rm -rf %s\n", prefix)
			} else if err := os.RemoveAll(prefix); err != nil {
				return fmt.Errorf("remove existing prefix %s: %w", prefix, err)
			}
		}
	}

	created := false
	if _, err := os.Lstat(prefix); os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, "compose: initialising new prefix")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "+ mkdir -p %s\n", prefix)
			fmt.Fprintf(os.Stderr, "+ WINEPREFIX=%s WINEARCH=%s %s --init\n", prefix, m.Arch, wineBoot)
			fmt.Fprintf(os.Stderr, "+ WINEPREFIX=%s %s -w\n", prefix, wineServer)
		} else {
			if err := os.MkdirAll(prefix, 0o755); err != nil {
				return err
			}
			if err := runWineBootstrap(prefix, m.Arch, wineBoot, "--init"); err != nil {
				return fmt.Errorf("wineboot --init failed: %w", err)
			}
			_ = runWineBootstrap(prefix, "", wineServer, "-w")
		}
		created = true
	} else {
		fmt.Fprintln(os.Stderr, "compose: prefix exists")
	}

	if !created && !opts.Rebuild && !opts.Refresh {
		fmt.Fprintln(os.Stderr, "compose: already composed (use --refresh to re-apply, --rebuild to recreate)")
		return nil
	}

	// 2. Prefix normalization (drop stale winemenubuilder RunServices entry)
	fmt.Fprintln(os.Stderr, "compose: normalising registry (drop stale winemenubuilder run entry)")
	if opts.DryRun {
		fmt.Fprintf(os.Stderr, "+ WINEPREFIX=%s WINEARCH=%s %s reg delete HKLM\\Software\\Microsoft\\Windows\\CurrentVersion\\RunServices /v winemenubuilder /f\n", prefix, m.Arch, wineBin)
		fmt.Fprintf(os.Stderr, "+ WINEPREFIX=%s %s -w\n", prefix, wineServer)
	} else {
		_ = runWineEnv(prefix, m.Arch, wineBin, "reg", "delete",
			`HKLM\Software\Microsoft\Windows\CurrentVersion\RunServices`,
			"/v", "winemenubuilder", "/f")
		_ = runWineEnv(prefix, "", wineServer, "-w")
	}

	// 2b. A prefix that does not ask for Mono says so in its own registry.
	//
	// The environment override only covers processes Cellar starts. Anything else
	// opening the prefix — winecfg, a wine command typed by hand — finds a prefix
	// with no Mono and asks, with a download dialog, whether to install it. Writing
	// the override into HKCU\Software\Wine\DllOverrides makes the prefix answer
	// that itself, once, whether or not Cellar is involved.
	//
	// Written by editing the user hive rather than by running `reg add`: this is
	// the same additive seed the rest of the pool uses, it needs no Wine, and it
	// cannot half-succeed.
	//
	// Only when nothing else wants mscoree: a prefix with .NET installed has
	// `*mscoree=native` here and must keep it, and a prefix that declares mono is
	// not asking this question at all.
	if m.Mono == "" && m.Dotnet == "" {
		if err := disableMonoPrompts(prefix, opts.DryRun); err != nil {
			return err
		}
	}

	// 3. Drive mappings (dosdevices)
	if err := setupDrives(cfh, prefix, m, opts.DryRun); err != nil {
		return err
	}

	// 4. Applications
	appNames, err := linkApplications(cfh, prefix, m, opts.DryRun)
	if err != nil {
		return err
	}

	// 4b. Host paths this prefix binds, and the drives that point at them
	if err := linkMounts(cfh, prefix, m, opts.DryRun); err != nil {
		return err
	}
	// The manifest names pool paths so it stays portable; dosdevices are resolved
	// by Wine relative to the prefix, so they have to be absolute here.
	devices := make(map[string]string, len(m.DOSDevices))
	for key, rel := range m.DOSDevices {
		devices[key] = cfh.ResolvePoolPath(rel)
	}
	if err := migrate.ApplyDOSMaps(prefix, devices, opts.DryRun); err != nil {
		return err
	}

	// 4c. State an installer left in the prefix: user files, native DLLs, fonts.
	// Without this an extraction is one-way — pull a font out, rebuild, it is gone.
	if err := migrate.LinkProfile(cfh, m.Prefix, prefix, opts.DryRun); err != nil {
		return err
	}
	if err := migrate.LinkLibraries(cfh, m.Prefix, prefix, opts.DryRun); err != nil {
		return err
	}
	if err := migrate.LinkFonts(cfh, prefix, opts.DryRun); err != nil {
		return err
	}
	// Cache and Anomalies are reconstructed from the pool, not from the manifest:
	// a path under Support/Prefixes/Anomalies/<prefix>/ is its own declaration.
	if err := migrate.LinkCache(cfh, m.Prefix, prefix, resolveComposeUser(m.WineUser), opts.DryRun); err != nil {
		return err
	}
	// A shared persona is deliberately last among the home links: if the prefix
	// also extracted one of these directories itself, that is two homes for one
	// path, and compose says so instead of picking a winner.
	if m.Profile != "" {
		res, err := migrate.LinkSharedProfile(cfh, migrate.SharedOptions{
			PrefixName:  m.Prefix,
			PrefixDir:   prefix,
			WineUser:    resolveComposeUser(m.WineUser),
			ProfileName: m.Profile,
			DryRun:      opts.DryRun,
		})
		if err != nil {
			return err
		}
		for _, warning := range res.Warned {
			fmt.Fprintf(os.Stderr, "compose: WARN %s\n", warning)
		}
		if len(res.Conflict) > 0 {
			return fmt.Errorf("profile %q conflicts with this prefix's own extraction: %s",
				m.Profile, strings.Join(res.Conflict, "; "))
		}
	}
	if err := migrate.LinkAnomalies(cfh, m.Prefix, prefix, opts.DryRun); err != nil {
		return err
	}

	// 5. DLLs, Fonts, and Runtime Components
	if err := installRuntimePayloads(cfh, prefix, m, wineBin, wineServer, winetricks, opts.DryRun); err != nil {
		return err
	}

	// 6. Persistent AppData
	wineUser := resolveComposeUser(m.WineUser)
	userDir := filepath.Join(prefix, "drive_c/users", wineUser)
	if err := linkAppDataEntries(cfh, prefix, userDir, m, opts.DryRun); err != nil {
		return err
	}

	// 7. Registry fragment seeding, session baseline, and Temp redirect
	if !opts.DryRun {
		_ = runWineEnv(prefix, "", wineServer, "-w")
	}
	if err := seedPrefixFragment(cfh, prefix, m, opts.DryRun); err != nil {
		return err
	}
	if err := seedRegistries(cfh, prefix, m, opts.DryRun); err != nil {
		return err
	}
	if err := setupCoreAndTemp(cfh, prefix, userDir, m, wineBin, created, opts.DryRun); err != nil {
		return err
	}

	// 8. Write .compose.lock stamp
	if !opts.DryRun {
		if err := writeComposeStamp(prefix, manifestPath, m, appNames); err != nil {
			return err
		}
	}

	fmt.Fprintln(os.Stderr, "compose: done")
	return nil
}

func setupDrives(cfh internal.CellarFH, prefix string, m internal.Manifest, dryRun bool) error {
	dosdev := filepath.Join(prefix, "dosdevices")
	if err := internal.EnsureDir(dosdev, dryRun); err != nil {
		return err
	}
	appDrive := m.AppDrive
	if appDrive == "" {
		appDrive = "d"
	}
	if err := linkTarget(cfh.Applications, filepath.Join(dosdev, strings.ToLower(appDrive)+":"), dryRun); err != nil {
		return err
	}

	unixDrive := m.UnixDrive
	if unixDrive == "" {
		unixDrive = "x"
	}
	return linkTarget(filepath.Join(cfh.Root, "Unix"), filepath.Join(dosdev, strings.ToLower(unixDrive)+":"), dryRun)
}

func linkApplications(cfh internal.CellarFH, prefix string, m internal.Manifest, dryRun bool) ([]string, error) {
	var appNames []string
	for _, app := range m.Apps {
		if app.Name == "" {
			continue
		}
		appNames = append(appNames, app.Name)
		src := internal.ResolvePath(cfh, app.Path)
		if st, err := os.Stat(src); err != nil || !st.IsDir() {
			fmt.Fprintf(os.Stderr, "compose: WARN app source missing: %s\n", src)
			continue
		}
		if app.Parent == "" {
			continue // the payload is not a drive_c directory app
		}
		parentDir := filepath.Join(prefix, "drive_c", app.Parent)
		if err := internal.EnsureDir(parentDir, dryRun); err != nil {
			return nil, err
		}
		if err := linkTarget(src, filepath.Join(parentDir, app.Name), dryRun); err != nil {
			return nil, err
		}
	}
	return appNames, nil
}

func linkAppDataEntries(cfh internal.CellarFH, prefix, userDir string, m internal.Manifest, dryRun bool) error {
	for _, entry := range m.AppData {
		if entry.App == "" {
			continue
		}
		if entry.Local != "" {
			if err := linkAppData(cfh, entry.Local, filepath.Join(userDir, "AppData/Local", entry.App), dryRun); err != nil {
				return err
			}
		}
		if entry.LocalLow != "" {
			if err := linkAppData(cfh, entry.LocalLow, filepath.Join(userDir, "AppData/LocalLow", entry.App), dryRun); err != nil {
				return err
			}
		}
		if entry.Roaming != "" {
			if err := linkAppData(cfh, entry.Roaming, filepath.Join(userDir, "AppData/Roaming", entry.App), dryRun); err != nil {
				return err
			}
		}
		if entry.ProgramData != "" {
			if err := linkAppData(cfh, entry.ProgramData, filepath.Join(prefix, "drive_c/ProgramData", entry.App), dryRun); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedPrefixFragment applies a whole-prefix capture — the state a prefix had
// before Cellar described it per app — from Support/Prefixes/Registries/<prefix>.
// Additive like every other seed: it adds keys, never prunes the hive.
// disableMonoPrompts writes the two DLL overrides that stop Wine asking whether to
// install Mono and Gecko, into the prefix's own user hive.
func disableMonoPrompts(prefix string, dryRun bool) error {
	// A prefix that already has an opinion keeps it: `*mscoree=native` means an
	// installed .NET Framework answers for mscoree, and disabling it would break
	// every .NET app in the prefix.
	if hasDLLOverride(filepath.Join(prefix, "user.reg"), "mscoree") ||
		hasDLLOverride(filepath.Join(prefix, "user.reg"), "mshtml") {
		return nil
	}

	const fragment = `WINE REGISTRY Version 2
;; Cellar: this prefix does not use Wine Mono or Gecko, and says so, so that Wine
;; does not offer to download them the next time anything opens it.
[Software\\Wine\\DllOverrides] 1700000000
"mscoree"="disabled"
"mshtml"="disabled"
`
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ seed HKCU\\Software\\Wine\\DllOverrides (mscoree, mshtml = disabled)\n")
		return nil
	}
	dir, err := os.MkdirTemp("", "cellar-nomono-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	frag := filepath.Join(dir, "User.reg")
	if err := os.WriteFile(frag, []byte(fragment), 0o644); err != nil {
		return err
	}
	if err := mergeFragmentInProcess(frag, filepath.Join(prefix, "user.reg"), "HKCU"); err != nil {
		return fmt.Errorf("record that this prefix has no Mono: %w", err)
	}
	return nil
}

// hasDLLOverride reports whether the hive already sets an override for a module,
// under its own name or as the all-apps `*module` form.
func hasDLLOverride(hive, module string) bool {
	parsed, err := registry.ParseFile(hive)
	if err != nil {
		return false
	}
	for path, key := range parsed.Keys {
		// Hive paths carry a root prefix (HKU\, HKCU\, or a leading separator),
		// so the check is on the tail, not the whole path.
		if !strings.HasSuffix(strings.TrimPrefix(path, `\`), `Software\Wine\DllOverrides`) {
			continue
		}
		for name := range key.Values {
			if name == module || name == "*"+module {
				return true
			}
		}
	}
	return false
}

func seedPrefixFragment(cfh internal.CellarFH, prefix string, m internal.Manifest, dryRun bool) error {
	fragDir := filepath.Join(cfh.SupportPrefixesRegistries, m.Prefix)
	for _, h := range []struct{ frag, hive, scope string }{
		{"System.reg", filepath.Join(prefix, "system.reg"), "HKLM"},
		{"User.reg", filepath.Join(prefix, "user.reg"), "HKCU"},
	} {
		src := filepath.Join(fragDir, h.frag)
		if st, err := os.Stat(src); err != nil || st.IsDir() {
			continue
		}
		fmt.Fprintf(os.Stderr, "compose: seeding prefix fragment: %s/%s\n", m.Prefix, h.frag)
		if dryRun {
			fmt.Fprintf(os.Stderr, "+ registry merge %s %s --root %s --apply\n", src, h.hive, h.scope)
			continue
		}
		if err := mergeFragmentInProcess(src, h.hive, h.scope); err != nil {
			return fmt.Errorf("seed prefix fragment %s/%s: %w", m.Prefix, h.frag, err)
		}
	}
	return nil
}

func seedRegistries(cfh internal.CellarFH, prefix string, m internal.Manifest, dryRun bool) error {
	seedSet := map[string]bool{}
	for _, a := range m.Apps {
		if a.Name != "" {
			seedSet[a.Name] = true
		}
	}
	for _, ad := range m.AppData {
		if ad.App != "" {
			seedSet[ad.App] = true
		}
	}
	seedApps := make([]string, 0, len(seedSet))
	for app := range seedSet {
		seedApps = append(seedApps, app)
	}
	slices.Sort(seedApps)

	for _, app := range seedApps {
		hives := []struct {
			frag  string
			hive  string
			scope string
		}{
			{"System.reg", filepath.Join(prefix, "system.reg"), "HKLM"},
			{"User.reg", filepath.Join(prefix, "user.reg"), "HKCU"},
		}
		for _, h := range hives {
			src := filepath.Join(cfh.SupportApplications, "Registries", app, h.frag)
			if st, err := os.Stat(src); err != nil || st.IsDir() {
				continue
			}
			fmt.Fprintf(os.Stderr, "compose: seeding registry: %s/%s\n", app, h.frag)
			if dryRun {
				fmt.Fprintf(os.Stderr, "+ registry merge %s %s --root %s --apply\n", src, h.hive, h.scope)
				continue
			}
			if err := mergeFragmentInProcess(src, h.hive, h.scope); err != nil {
				return fmt.Errorf("seed registry %s/%s: %w", app, h.frag, err)
			}
		}
	}
	return nil
}

func mergeFragmentInProcess(fragPath, targetPath, rootSpec string) error {
	roots, err := registry.ParseRoots([]string{rootSpec})
	if err != nil {
		return err
	}
	scope := roots[0].Scope
	if err := registry.RequireScope(roots, scope, targetPath); err != nil {
		return err
	}

	frag, err := registry.ParseFile(fragPath)
	if err != nil {
		return err
	}

	target, err := registry.ParseFile(targetPath)
	if err != nil {
		return err
	}

	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return err
	}

	if err := os.WriteFile(targetPath+".registry.bak", raw, 0o644); err != nil {
		return err
	}

	// Seed, not MergeInto: a fragment must add its keys, never prune the hive.
	merged := registry.Seed(frag, target, roots, scope)
	return os.WriteFile(targetPath, []byte(merged.Dump()), 0o644)
}

// setupCoreAndTemp snapshots the core hives and points Temp at the pool.
//
// The core is only written when compose created the prefix, because it is the
// state *before* any use: refreshing a populated prefix and calling the result
// "what compose produced" is how a drifted prefix came to look clean, and why
// the fold and the drift check had nothing honest to compare against.
func setupCoreAndTemp(cfh internal.CellarFH, prefix, userDir string, m internal.Manifest, wineBin string, created, dryRun bool) error {
	prefixName := m.Prefix
	coreDir := cfh.CoreDir(prefixName)

	if created {
		if err := internal.EnsureDir(coreDir, dryRun); err != nil {
			return err
		}
		for _, hive := range []string{"system", "user"} {
			src := filepath.Join(prefix, hive+".reg")
			dst := filepath.Join(coreDir, hive+".reg")
			if err := internal.CopyFileOverwrite(src, dst, dryRun); err != nil {
				return err
			}
		}
		if !dryRun {
			if err := internal.SaveCoreMeta(cfh, prefixName, internal.CoreMeta{
				Fresh:    true,
				Runner:   m.Runner,
				Arch:     m.Arch,
				Wineboot: wineVersion(wineBin),
				Created:  time.Now(),
			}); err != nil {
				return err
			}
		}
	} else {
		fmt.Fprintf(os.Stderr, "compose: core kept as is: %s\n", coreDir)
	}

	// One scheme for all of the prefix's disposable state: Support/Cache/<prefix>/
	// mirrors the drive_c path, so a purge is one rm and a repair cache (the MSIs
	// in windows/Installer) survives a rebuild for free.
	return migrate.LinkCache(cfh, prefixName, prefix, resolveComposeUser(m.WineUser), dryRun)
}

func writeComposeStamp(prefix, manifestPath string, m internal.Manifest, appNames []string) error {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	stamp := internal.ComposeStamp{
		Manifest:       manifestPath,
		ManifestSHA256: fmt.Sprintf("%x", sum),
		Runner:         m.Runner,
		Arch:           m.Arch,
		Apps:           appNames,
		Composed:       time.Now(),
	}

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(stamp); err != nil {
		return err
	}
	if err := os.WriteFile(internal.ComposeStampPath(prefix), buf.Bytes(), 0o644); err != nil {
		return err
	}
	// the legacy stamp is superseded: leaving it behind invites a reader to
	// believe whichever one it happens to open first
	if err := os.Remove(internal.LegacyComposeStampPath(prefix)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// wineVersion is recorded with the core so a core can be matched to the runtime
// that produced it. Missing is not fatal: provenance without a version is still
// better than none.
func wineVersion(wineBin string) string {
	out, err := exec.Command(wineBin, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// linkMounts gives every [mounts] alias a path inside the pool: a symlink to the
// host directory, at Support/Prefixes/Mounts/<prefix>/<alias>. Outside a session
// it resolves straight through; inside one, run binds the host path over it, the
// same way bridges work. A drive letter can then point at a pool path and stay
// valid under both.
func linkMounts(cfh internal.CellarFH, prefix string, m internal.Manifest, dryRun bool) error {
	if len(m.Mounts) == 0 {
		return nil
	}
	dir := cfh.MountsDir(m.Prefix)
	if err := internal.EnsureDir(dir, dryRun); err != nil {
		return err
	}

	aliases := make([]string, 0, len(m.Mounts))
	for alias := range m.Mounts {
		aliases = append(aliases, alias)
	}
	slices.Sort(aliases)

	for _, alias := range aliases {
		target := m.Mounts[alias]
		if !internal.DirExists(target) {
			fmt.Fprintf(os.Stderr, "compose: WARN mount %s: %s is not a directory on this host\n", alias, target)
			continue
		}
		if err := linkTarget(target, filepath.Join(dir, alias), dryRun); err != nil {
			return err
		}
	}
	return nil
}

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"Cellar/internal"
	"Cellar/internal/compose"
	"Cellar/internal/migrate"
	"Cellar/internal/ntobjects"
	"Cellar/internal/obfs"
	"Cellar/internal/registry"
	"Cellar/internal/run"
	"Cellar/internal/status"
	cellarsync "Cellar/internal/sync"
	"Cellar/internal/verify"

	"github.com/BurntSushi/toml"
)

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

type ParsedCLI struct {
	MainFlags        []string
	Subcommand       string
	SubcommandFlags  []string
	PassthroughFlags []string
}

var multicallCommands = map[string]bool{
	"new": true, "compose": true, "run": true, "status": true,
	"verify": true, "sync": true, "import": true, "migrate": true,
	"migrate-appdata": true, "registry": true,
}

func parseCLI(argv []string) ParsedCLI {
	var out ParsedCLI
	if len(argv) == 0 {
		return out
	}

	raw := argv[1:]
	if sep := slices.Index(raw, "--"); sep >= 0 {
		out.PassthroughFlags = append([]string(nil), raw[sep+1:]...)
		raw = raw[:sep]
	}

	invoked := filepath.Base(argv[0])
	if multicallCommands[invoked] {
		out.Subcommand = invoked
		out.SubcommandFlags = raw
		return out
	}

	subIdx := -1
	for i := 0; i < len(raw); i++ {
		tok := raw[i]
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			subIdx = i
			break
		}
		out.MainFlags = append(out.MainFlags, tok)
		if (tok == "--root" || tok == "-root") && i+1 < len(raw) {
			i++
			out.MainFlags = append(out.MainFlags, raw[i])
		}
	}

	if subIdx >= 0 {
		out.Subcommand = raw[subIdx]
		out.SubcommandFlags = raw[subIdx+1:]
	}
	return out
}

func main() {
	if err := dispatch(os.Args); err != nil {
		if exitErr, ok := errors.AsType[run.ExitError](err); ok {
			os.Exit(exitErr.Code)
		}
		fmt.Fprintf(os.Stderr, "cellar: %v\n", err)
		os.Exit(1)
	}
}

func dispatch(argv []string) error {
	cli := parseCLI(argv)

	mainFS := flag.NewFlagSet("cellar", flag.ExitOnError)
	rootFlag := mainFS.String("root", "", "Cellar root directory (overrides WIN_ROOT)")
	helpFlag := mainFS.Bool("help", false, "show usage")
	mainFS.BoolVar(helpFlag, "h", false, "show usage")
	_ = mainFS.Parse(cli.MainFlags)

	if *helpFlag || cli.Subcommand == "" || cli.Subcommand == "help" {
		printUsage()
		return nil
	}

	winRoot := *rootFlag
	if winRoot == "" {
		winRoot = os.Getenv("WIN_ROOT")
	}
	if winRoot == "" {
		winRoot = "/Windows"
	}
	cfh, err := internal.NewCellarFH(winRoot)
	if err != nil {
		return err
	}

	if len(cli.PassthroughFlags) > 0 && cli.Subcommand != "run" {
		return fmt.Errorf("%s: unexpected argument(s) after --: %s",
			cli.Subcommand, strings.Join(cli.PassthroughFlags, " "))
	}

	return runSubcommand(cfh, cli)
}

func runSubcommand(cfh internal.CellarFH, cli ParsedCLI) error {
	switch cli.Subcommand {
	case "new":
		return cmdNew(cfh, cli.SubcommandFlags)
	case "compose":
		return cmdCompose(cfh, cli.SubcommandFlags)
	case "run":
		return cmdRun(cfh, cli)
	case "status":
		return cmdStatus(cfh, cli.SubcommandFlags)
	case "verify":
		return cmdVerify(cfh, cli.SubcommandFlags)
	case "sync":
		return cmdSync(cfh, cli.SubcommandFlags)
	case "import":
		return cmdImport(cfh, cli.SubcommandFlags)
	case "migrate":
		return cmdMigrate(cfh, cli.SubcommandFlags)
	case "migrate-appdata":
		return cmdMigrateAppData(cfh, cli.SubcommandFlags)
	case "adopt":
		return cmdAdopt(cfh, cli.SubcommandFlags)
	case "profile":
		return cmdProfile(cfh, cli.SubcommandFlags)
	case "nt_objectmount":
		return cmdNTObjectMount(cfh, cli.SubcommandFlags)
	case "nt_objectumount":
		return cmdNTObjectUmount(cfh, cli.SubcommandFlags)
	case "__ob-fuse":
		return cmdOBFuse(cfh, cli.SubcommandFlags)
	case "capture":
		return cmdCapture(cfh, cli.SubcommandFlags)
	case "migrate-core":
		return cmdMigrateCore(cfh, cli.SubcommandFlags)
	case "registry":
		return cmdRegistry(cli.SubcommandFlags)
	case "__mount-session":
		return run.MountSession(cli.SubcommandFlags)
	case "__wine-flush":
		return run.FlushWine(cli.SubcommandFlags)
	default:
		printUsage()
		return fmt.Errorf("unknown subcommand %q", cli.Subcommand)
	}
}

// parseVerbFlags parses arguments the way people write them: flags and
// positionals in any order.
//
// Two things make this necessary. stdlib flag stops at the first positional, so
// `import <path> --name x` silently dropped --name and generated a manifest
// under the source's name; and the global scan in parseCLI takes every flag
// before the verb as a *main* flag, so `import --name x <path>` was read as
// "verb x" and answered with a usage line. Both turned a documented flag into a
// no-op.
//
// `run` deliberately does not use this: there, arguments after the first
// positional belong to the application, and `run <prefix> <app> -n` must forward
// -n rather than dry-run.
func parseVerbFlags(fs *flag.FlagSet, args []string) {
	flags, positional := splitFlags(fs, args)
	_ = fs.Parse(append(flags, positional...))
}

// splitFlags keeps flag values attached to their flags and preserves the order
// within each group.
func splitFlags(fs *flag.FlagSet, args []string) (flags, positional []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		// "-" is stdin, and "--" is a separator: both are positionals.
		if arg == "-" || arg == "--" || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(arg, "-")
		if strings.ContainsRune(name, '=') {
			continue // --flag=value
		}
		f := fs.Lookup(name)
		if f == nil {
			continue // unknown: let Parse report it
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return flags, positional
}

func printUsage() {
	fmt.Fprint(os.Stderr, `usage: cellar [--root <path>] <command> [options] [-- passthrough-args...]

commands:
  new               scaffold a new prefix manifest under /Windows/Prefixes/.manifests
  compose           materialize a Wine prefix from its manifest
  run               launch an app inside a sandboxed overlay session
  status            show pool inventory, prefixes, and active sessions
  verify            validate pool invariants, manifests, runners, and symlinks
  sync              dedupe library files across /Windows and refresh prefixes
  import            inspect an existing prefix and generate its manifest
  migrate           relocate an existing Wine prefix into /Windows/Prefixes
  migrate-appdata   externalize AppData/ProgramData into /Windows/Support
  migrate-core      move fold references out of Support/Cache into Support/Prefixes/Core
  capture           record what a prefix holds beyond its core, so --rebuild restores it
  adopt             run every extraction on a prefix, so it stops being a pet
  profile           list or create the shared per-user personas (Profile/)
  nt_objectmount    mount a prefix's NT object namespace read-only (WinObj-style)
  nt_objectumount   unmount it, and remove the mountpoint
  registry          inspect, diff, fold, absorb, or merge Wine .reg hives
`)
}

// --- new -------------------------------------------------------------------

func cmdNew(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	runner := fs.String("runner", "", "runner path relative to /Windows")
	force := fs.Bool("force", false, "overwrite existing manifest")
	parseVerbFlags(fs, args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar new [--runner <rel>] [--force] <name>")
	}

	name, err := internal.NameFromArg(fs.Arg(0))
	if err != nil {
		return err
	}
	manifest := internal.NewManifest(cfh, name, *runner)

	if err := internal.EnsurePoolDirs(cfh); err != nil {
		return err
	}
	dest := filepath.Join(cfh.Manifests, name+".toml")

	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if !*force {
		flags = os.O_CREATE | os.O_WRONLY | os.O_EXCL
	}
	f, err := os.OpenFile(dest, flags, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("manifest already exists: %s (pass --force to overwrite)", dest)
		}
		return err
	}
	defer f.Close()

	if err := toml.NewEncoder(f).Encode(manifest); err != nil {
		return err
	}
	fmt.Printf("created %s\n", dest)
	return nil
}

// --- compose ---------------------------------------------------------------

func cmdCompose(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("compose", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "print actions, change nothing")
	fs.BoolVar(dryRun, "n", false, "print actions, change nothing")
	refresh := fs.Bool("refresh", false, "re-apply components/appdata and rewrite stamp")
	rebuild := fs.Bool("rebuild", false, "remove and recreate the prefix first")
	force := fs.Bool("force", false, "rebuild even if the prefix holds state no fragment describes")
	parseVerbFlags(fs, args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar compose [-n|--dry-run] [--refresh] [--rebuild] <name>")
	}
	return compose.Run(cfh, compose.Options{
		Name:    fs.Arg(0),
		DryRun:  *dryRun,
		Refresh: *refresh,
		Rebuild: *rebuild,
		Force:   *force,
	})
}

// --- run -------------------------------------------------------------------

func cmdRun(cfh internal.CellarFH, cli ParsedCLI) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "print bwrap command without executing")
	fs.BoolVar(dryRun, "n", false, "print bwrap command without executing")
	noOverlay := fs.Bool("no-overlay", false, "run directly against prefix without overlayfs")
	discard := fs.Bool("discard", false, "run a tool, not an app: fold nothing and need no core")
	_ = fs.Parse(cli.SubcommandFlags)

	positional := fs.Args()
	if len(positional) < 1 {
		return fmt.Errorf("usage: cellar run [-n|--dry-run] [--no-overlay] <prefix> [app] [-- app-args...]")
	}

	appName := ""
	extra := append([]string(nil), cli.PassthroughFlags...)
	if len(positional) >= 2 {
		appName = positional[1]
		if len(positional) > 2 {
			extra = append(append([]string(nil), positional[2:]...), extra...)
		}
	}

	return run.Run(cfh, run.Options{
		Name:      positional[0],
		App:       appName,
		Args:      extra,
		DryRun:    *dryRun,
		NoOverlay: *noOverlay,
		Discard:   *discard,
	})
}

// --- status ----------------------------------------------------------------

func cmdStatus(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	noSizes := fs.Bool("no-sizes", false, "skip calculating directory sizes")
	appsView := fs.Bool("apps", false, "show installed applications view")
	porcelain := fs.Bool("porcelain", false, "tab-separated records for scripts: name arch mode apps appdata size_bytes state runner")
	parseVerbFlags(fs, args)

	return status.Run(cfh, status.Options{
		Names:     fs.Args(),
		NoSizes:   *noSizes,
		AppsView:  *appsView,
		Porcelain: *porcelain,
	})
}

// --- verify ----------------------------------------------------------------

func cmdVerify(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	strict := fs.Bool("strict", false, "treat warnings as failures")
	deep := fs.Bool("deep", false, "also scan each prefix for dangling symlinks")
	parseVerbFlags(fs, args)

	return verify.Run(cfh, verify.Options{
		Names:  fs.Args(),
		Strict: *strict,
		Deep:   *deep,
	})
}

// --- sync ------------------------------------------------------------------

func cmdSync(cfh internal.CellarFH, args []string) error {
	opts := cellarsync.DefaultOptions()
	fs := flag.NewFlagSet("sync", flag.ExitOnError)

	dryRun := fs.Bool("n", false, "report only (default)")
	fs.BoolVar(dryRun, "dry-run", false, "report only (default)")
	apply := fs.Bool("a", false, "make changes")
	fs.BoolVar(apply, "apply", false, "make changes")
	verbose := fs.Bool("v", false, "list every file linked")
	fs.BoolVar(verbose, "verbose", false, "list every file linked")

	noDedupe := fs.Bool("no-dedupe", false, "skip the hardlink step")
	noApps := fs.Bool("no-apps", false, "do not dedupe under Applications")
	dotnet := fs.Bool("dotnet", false, "also dedupe prefix windows/Microsoft.NET and assembly")
	winsxs := fs.Bool("winsxs", false, "also dedupe prefix windows/winsxs")
	fonts := fs.Bool("fonts", false, "also dedupe prefix windows/Fonts")
	fullWindows := fs.Bool("full-windows", false, "same as --dotnet --winsxs --fonts")

	refresh := fs.Bool("refresh-prefixes", true, "force the compose step")
	noRefresh := fs.Bool("no-refresh-prefixes", false, "skip the compose step")
	minSize := fs.Int64("min-size", opts.MinSize, "ignore files smaller than N bytes")
	extCSV := fs.String("extensions", strings.Join(cellarsync.DefaultExtensions, ","), "space/comma-separated extensions")

	parseVerbFlags(fs, args)
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument: %s", fs.Arg(0))
	}

	opts.Apply = *apply && !*dryRun
	opts.Verbose = *verbose
	opts.Dedupe = !*noDedupe
	opts.IncludeApps = !*noApps
	opts.IncludeDotnet = *dotnet || *fullWindows
	opts.IncludeWinSxS = *winsxs || *fullWindows
	opts.IncludeFonts = *fonts || *fullWindows
	opts.RefreshPrefixes = *refresh && !*noRefresh
	opts.MinSize = *minSize
	opts.Extensions = []string{*extCSV}

	return cellarsync.Run(cfh, opts)
}

// --- import ----------------------------------------------------------------

func cmdImport(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	name := fs.String("name", "", "override derived manifest/prefix name")
	moveMode := fs.String("move", "link", "migration mode if outside /Windows/Prefixes (link|keep|delete)")
	force := fs.Bool("force", false, "overwrite existing manifest")
	dryRun := fs.Bool("dry-run", false, "print actions, change nothing")
	fs.BoolVar(dryRun, "n", false, "print actions, change nothing")
	parseVerbFlags(fs, args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar import [--name <name>] [--move link|keep|delete] [--force] [-n] <prefix-path-or-name>")
	}
	if !*dryRun {
		if err := internal.EnsurePoolDirs(cfh); err != nil {
			return err
		}
	}
	return migrate.Import(cfh, migrate.ImportOptions{
		SourcePrefix: fs.Arg(0),
		Name:         *name,
		Mode:         *moveMode,
		Force:        *force,
		DryRun:       *dryRun,
	})
}

// --- NT objects ------------------------------------------------------------

func cmdNTObjectMount(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("nt_objectmount", flag.ExitOnError)
	porcelain := fs.Bool("porcelain", false, "one tab-separated record: prefix, mountpoint, mode")
	ttl := fs.Duration("ttl", 2*time.Second, "how long a directory listing is reused before asking wineserver again")
	parseVerbFlags(fs, args)
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar nt_objectmount [--porcelain] [--ttl 2s] <prefix>")
	}
	name, err := internal.NameFromArg(fs.Arg(0))
	if err != nil {
		return err
	}
	prefixDir := filepath.Join(cfh.Prefixes, name)
	if !internal.IsWinePrefix(prefixDir) {
		return fmt.Errorf("%s: not a composed prefix at %s", name, prefixDir)
	}
	if _, err := internal.LoadManifestByArg(cfh, name); err != nil {
		return err
	}

	if err := internal.EnsurePoolDirs(cfh); err != nil {
		return err
	}
	mountpoint := cfh.NTObjectsDir(name)
	if obfs.Mounted(mountpoint) {
		return fmt.Errorf("%s is already mounted at %s (cellar nt_objectumount %s)", name, mountpoint, name)
	}
	if err := os.MkdirAll(mountpoint, 0o755); err != nil {
		return err
	}

	logDir := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "cellar")
	if logDir == "/cellar" || os.Getenv("XDG_RUNTIME_DIR") == "" {
		logDir = filepath.Join(os.TempDir(), fmt.Sprintf("cellar-%d", os.Getuid()))
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(logDir, "obfs-"+name+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer logFile.Close()

	child := exec.Command(internal.SelfExecutable(), "--root", cfh.Root, "__ob-fuse", "--prefix", name, "--mount", mountpoint, "--ttl", ttl.String())
	child.Stdout = logFile
	child.Stderr = logFile
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return fmt.Errorf("start obfs: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(obfsPidPath(cfh, name)), 0o755); err == nil {
		_ = os.WriteFile(obfsPidPath(cfh, name), []byte(fmt.Sprintf("%d\n", child.Process.Pid)), 0o644)
	}
	// Detach: the daemon outlives this process and is reaped by init.
	_ = child.Process.Release()

	deadline := time.Now().Add(15 * time.Second)
	for !obfs.Mounted(mountpoint) {
		if time.Now().After(deadline) {
			if data, readErr := os.ReadFile(logPath); readErr == nil {
				return fmt.Errorf("mount did not appear (log: %s)\n%s", logPath, strings.TrimSpace(string(data)))
			}
			return fmt.Errorf("mount did not appear; see %s", logPath)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if *porcelain {
		fmt.Printf("%s\t%s\tro\n", name, mountpoint)
		return nil
	}
	fmt.Printf("mounted %s at %s (read-only)\n", name, mountpoint)
	if data, err := os.ReadFile(filepath.Join(mountpoint, ".offline")); err == nil {
		fmt.Fprintf(os.Stderr, "nt_objectmount: WARN wineserver was unreachable; this is the offline view\n  %s\n",
			strings.TrimSpace(string(data)))
	}
	return nil
}

func cmdNTObjectUmount(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("nt_objectumount", flag.ExitOnError)
	all := fs.Bool("all", false, "unmount every prefix")
	porcelain := fs.Bool("porcelain", false, "one tab-separated record per unmounted prefix")
	parseVerbFlags(fs, args)

	var targets []string
	if *all {
		for _, mountpoint := range obfs.MountedUnder(cfh.NTObjects) {
			targets = append(targets, filepath.Base(mountpoint))
		}
		sort.Strings(targets)
	} else {
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: cellar nt_objectumount <prefix> | --all")
		}
		name, err := internal.NameFromArg(fs.Arg(0))
		if err != nil {
			return err
		}
		targets = []string{name}
	}
	if len(targets) == 0 {
		fmt.Fprintln(os.Stderr, "nt_objectumount: nothing mounted")
		return nil
	}

	for _, name := range targets {
		mountpoint := cfh.NTObjectsDir(name)
		// Ask the daemon first: it made the mount, so it can unmount it without
		// anyone needing privileges. Only if that fails do we unmount from outside.
		stopOBFSDaemon(cfh, name)
		if err := obfs.Unmount(mountpoint); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		// Give the daemon a moment to see the mount go away before the directory
		// under it is removed.
		for i := 0; i < 40 && obfs.Mounted(mountpoint); i++ {
			time.Sleep(50 * time.Millisecond)
		}
		if err := os.Remove(mountpoint); err != nil && !os.IsNotExist(err) {
			if obfs.Mounted(mountpoint) {
				return fmt.Errorf("%s: still mounted, not removing %s", name, mountpoint)
			}
			// Something was written under the mountpoint between unmount and now.
			if removeErr := os.RemoveAll(mountpoint); removeErr != nil {
				return removeErr
			}
		}
		if *porcelain {
			fmt.Printf("%s\t%s\tunmounted\n", name, mountpoint)
		} else {
			fmt.Printf("unmounted %s\n", mountpoint)
		}
	}
	// The container itself stays. It is part of the pool's shape — one directory
	// that exists whether or not a view is mounted in it — and what goes is the
	// projection, not the place a projection would appear.
	if err := os.MkdirAll(cfh.NTObjects, 0o755); err != nil {
		return err
	}
	return nil
}

// stopOBFSDaemon signals the daemon for a prefix and waits for its mount to go.
func stopOBFSDaemon(cfh internal.CellarFH, name string) {
	pidPath := obfsPidPath(cfh, name)
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return
	}
	pid := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err != nil || pid <= 0 {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = proc.Signal(syscall.SIGTERM)
	mountpoint := cfh.NTObjectsDir(name)
	for i := 0; i < 100; i++ {
		if !obfs.Mounted(mountpoint) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = os.Remove(pidPath)
}

// cmdOBFuse is the daemon behind nt_objectmount. It serves the mount until the
// kernel tells it the mount is gone.
func cmdOBFuse(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("__ob-fuse", flag.ExitOnError)
	name := fs.String("prefix", "", "prefix to project")
	mountpoint := fs.String("mount", "", "mountpoint")
	ttl := fs.Duration("ttl", 2*time.Second, "snapshot lifetime")
	parseVerbFlags(fs, args)
	if *name == "" || *mountpoint == "" {
		return fmt.Errorf("__ob-fuse: --prefix and --mount are required")
	}

	m, err := internal.LoadManifestByArg(cfh, *name)
	if err != nil {
		return err
	}
	prefixDir := filepath.Join(cfh.Prefixes, m.Prefix)

	source := probeSource{cfh: cfh, m: m, prefixDir: prefixDir}
	server, err := obfs.Serve(source, *mountpoint, *ttl)
	if err != nil {
		return err
	}

	// This process made the mount, so this process is the one that can take it
	// down without fighting for privileges.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-signals
		if err := server.Unmount(); err != nil {
			fmt.Fprintf(os.Stderr, "obfs: unmount: %v\n", err)
		}
	}()

	server.Wait()
	return nil
}

// obfsPidPath is where nt_objectmount records the pid of the daemon serving a
// prefix, so nt_objectumount can ask it to unmount itself.
func obfsPidPath(cfh internal.CellarFH, prefixName string) string {
	return filepath.Join(internal.RuntimePath(cfh, "obfs"), prefixName+".pid")
}

// probeSource asks wineserver for the namespace, and degrades to the offline view
// rather than failing the mount: an offline view is useful and honest, a mount
// that refuses to appear is neither.
type probeSource struct {
	cfh       internal.CellarFH
	m         internal.Manifest
	prefixDir string
}

func (p probeSource) Snapshot() (*ntobjects.Snapshot, error) {
	snap := ntobjects.Probe(p.cfh, p.m.Prefix, p.m.Runner, p.m.Arch, p.prefixDir)
	return snap, nil
}

// --- profile ---------------------------------------------------------------

func cmdProfile(cfh internal.CellarFH, args []string) error {
	if len(args) > 0 && args[0] == "new" {
		fs := flag.NewFlagSet("profile new", flag.ExitOnError)
		parseVerbFlags(fs, args[1:])
		rest := fs.Args()
		if len(rest) < 1 {
			return fmt.Errorf("usage: cellar profile new <name> [dir...]")
		}
		name := rest[0]
		if err := internal.EnsurePoolDirs(cfh); err != nil {
			return err
		}
		root := cfh.SharedProfileDir(name)
		for _, dir := range append([]string{"."}, rest[1:]...) {
			if dir != "." && strings.ContainsAny(dir, "/\\") {
				return fmt.Errorf("profile directory %q must be one name, not a path", dir)
			}
			if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
				return err
			}
		}
		fmt.Printf("profile: %s at %s\n", name, root)
		if len(rest) == 1 {
			// Nothing presents until a directory with something in it exists.
			fmt.Fprintf(os.Stderr, "profile: %q is empty; name the directories it should present, e.g. cellar profile new %s Documents %q\n",
				name, name, "Saved Games")
		}
		return nil
	}

	fs := flag.NewFlagSet("profile", flag.ExitOnError)
	porcelain := fs.Bool("porcelain", false, "one tab-separated record per persona and directory")
	parseVerbFlags(fs, args)

	profiles, err := migrate.ListSharedProfiles(cfh)
	if err != nil {
		return err
	}

	if *porcelain {
		for _, p := range profiles {
			if len(p.Dirs) == 0 {
				fmt.Printf("%s\t-\t0\n", p.Name)
				continue
			}
			for _, dir := range p.Dirs {
				fmt.Printf("%s\t%s\t%d\n", p.Name, dir, internal.DirApparentSize(filepath.Join(cfh.SharedProfileDir(p.Name), dir)))
			}
		}
		return nil
	}

	if len(profiles) == 0 {
		fmt.Fprintf(os.Stderr, "profile: no shared profiles yet (cellar profile new <name> <dir>...)\n")
		return nil
	}
	for _, p := range profiles {
		fmt.Printf("%s\n", p.Name)
		if len(p.Dirs) == 0 {
			fmt.Printf("  (empty)\n")
			continue
		}
		for _, dir := range p.Dirs {
			fmt.Printf("  %-20s %s\n", dir, internal.FormatHumanSize(internal.DirApparentSize(filepath.Join(cfh.SharedProfileDir(p.Name), dir))))
		}
	}
	return nil
}

// --- adopt -----------------------------------------------------------------

// adoptable lists the steps in the order adopt runs them: files first, then the
// registry against whatever core the prefix has, so the capture sees the prefix
// as it will be.
var adoptable = []string{"apps", "libs", "fonts", "profile", "dosmaps", "appdata", "cache", "anomalies", "capture"}

func cmdAdopt(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("adopt", flag.ExitOnError)
	dryRunFlag := fs.Bool("dry-run", false, "print actions, change nothing (the default)")
	fs.BoolVar(dryRunFlag, "n", false, "print actions, change nothing (the default)")
	apply := fs.Bool("apply", false, "make changes (the default is a dry run)")
	var skip multiFlag
	fs.Var(&skip, "skip", "step to leave out: apps, profile, fonts, libs, appdata, capture (repeatable)")
	force := fs.Bool("force", false, "adopt a launcher-managed prefix too")
	sharedProfile := fs.String("profile", "", "extract the home directories into a shared persona under /Windows/Profile/<name>")
	parseVerbFlags(fs, args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar adopt [--apply] [--skip <step>] <prefix>...")
	}

	skipped := map[string]bool{}
	for _, s := range skip {
		valid := false
		for _, step := range adoptable {
			if s == step {
				valid = true
			}
		}
		if !valid {
			return fmt.Errorf("unknown step %q (want one of: %s)", s, strings.Join(adoptable, ", "))
		}
		skipped[s] = true
	}
	dryRun := !*apply || *dryRunFlag
	if !dryRun {
		if err := internal.EnsurePoolDirs(cfh); err != nil {
			return err
		}
	}

	for _, arg := range fs.Args() {
		name, err := internal.NameFromArg(arg)
		if err != nil {
			return err
		}
		prefixDir := filepath.Join(cfh.Prefixes, name)
		if !internal.IsWinePrefix(prefixDir) {
			return fmt.Errorf("%s: not a composed prefix at %s", name, prefixDir)
		}
		m, err := internal.LoadManifestByArg(cfh, name)
		if err != nil {
			return err
		}
		if m.Launcher != "" && !*force {
			return fmt.Errorf("%s is launcher-managed (%s) and owns its own prefix; pass --force to adopt it anyway",
				name, m.Launcher)
		}

		runnerDir := ""
		if m.Runner != "" {
			runnerDir = internal.ResolvePath(cfh, m.Runner)
		}
		fmt.Fprintf(os.Stderr, "adopt: %s%s\n", name, map[bool]string{true: " (dry run)", false: ""}[dryRun])

		if !skipped["apps"] {
			if _, err := migrate.Applications(cfh, migrate.ApplicationsOptions{
				PrefixName: name, PrefixDir: prefixDir, DryRun: dryRun,
			}); err != nil {
				return err
			}
		}
		if !skipped["libs"] {
			if _, err := migrate.Libraries(cfh, migrate.LibrariesOptions{
				PrefixName: name, PrefixDir: prefixDir, RunnerDir: runnerDir, DryRun: dryRun,
			}); err != nil {
				return err
			}
		}
		if !skipped["fonts"] {
			if _, err := migrate.Fonts(cfh, migrate.FontsOptions{
				PrefixDir: prefixDir, RunnerDir: runnerDir, DryRun: dryRun,
			}); err != nil {
				return err
			}
		}
		wineUser, err := migrate.WineUser(prefixDir, m.WineUser)
		if err != nil {
			return err
		}
		if !skipped["profile"] {
			// Joining a persona means one home for both: whatever this prefix already
			// extracted moves into it rather than staying behind as a second copy.
			if *sharedProfile != "" && !dryRun {
				moved, err := migrate.MoveProfileDirs(cfh, name, wineUser, *sharedProfile, dryRun)
				if err != nil {
					return err
				}
				for _, dir := range moved {
					fmt.Fprintf(os.Stderr, "adopt: %s: moved %s into profile %q\n", name, dir, *sharedProfile)
				}
			}
			if _, err := migrate.Profile(cfh, migrate.ProfileOptions{
				PrefixName: name, PrefixDir: prefixDir, DryRun: dryRun,
				SharedName: *sharedProfile,
			}); err != nil {
				return err
			}
		}
		if *sharedProfile != "" {
			m.Profile = *sharedProfile
		}
		if !skipped["dosmaps"] {
			devices := make(map[string]string, len(m.DOSDevices))
			for key, rel := range m.DOSDevices {
				devices[key] = cfh.ResolvePoolPath(rel)
			}
			if err := migrate.ApplyDOSMaps(prefixDir, devices, dryRun); err != nil {
				return err
			}
			// Same defaults compose applies, so an unset app_drive still means "d".
			appDrive, unixDrive := m.AppDrive, m.UnixDrive
			if appDrive == "" {
				appDrive = "d"
			}
			if unixDrive == "" {
				unixDrive = "x"
			}
			found, err := migrate.DOSMaps(migrate.DOSMapsOptions{
				PrefixDir: prefixDir,
				DryRun:    dryRun,
				Ignore:    []string{appDrive, unixDrive},
			})
			if err != nil {
				return err
			}
			// A device letter that is already in the manifest keeps what the manifest
			// says: adopt records what it found, it does not overrule a declaration.
			// Letters compose generates itself are not discoveries either — writing
			// app_drive into [dosdevices] would state the same fact twice.
			for _, entry := range found.Entries {
				if _, declared := m.DOSDevices[entry.Device]; declared {
					continue
				}
				if !dryRun {
					if m.DOSDevices == nil {
						m.DOSDevices = map[string]string{}
					}
					m.DOSDevices[entry.Device] = entry.Target
				}
			}
		}
		if !skipped["appdata"] {
			if err := migrate.AppData(cfh, migrate.AppDataOptions{
				PrefixArg: name, Apply: !dryRun, All: true,
			}); err != nil {
				return err
			}
		}
		if !skipped["cache"] {
			if _, err := migrate.Cache(cfh, migrate.CacheOptions{
				PrefixName: name, PrefixDir: prefixDir, WineUser: wineUser, DryRun: dryRun,
			}); err != nil {
				return err
			}
		}
		// Last file pass: whatever no rule above claimed.
		if !skipped["anomalies"] {
			if _, err := migrate.Anomalies(cfh, migrate.AnomaliesOptions{
				PrefixName: name, PrefixDir: prefixDir, DryRun: dryRun,
			}); err != nil {
				return err
			}
		}
		if !skipped["capture"] {
			res, err := migrate.CaptureRegistry(cfh, migrate.CaptureRegistryOptions{
				PrefixName: name, PrefixDir: prefixDir, DryRun: dryRun,
			})
			if err != nil {
				return err
			}
			if !dryRun && (res.KeysCaptured > 0 || res.ValuesCaptured > 0) {
				fmt.Printf("adopt: %s: captured %d keys, %d values\n", name, res.KeysCaptured, res.ValuesCaptured)
			}
		}

		// The manifest has to say what was extracted, or compose cannot put it back.
		if !dryRun {
			if apps := internal.DetectApps(cfh, prefixDir); len(apps) > 0 {
				m.Apps = apps
			}
			if err := m.Save(cfh.ManifestFile(name)); err != nil {
				return err
			}
			fmt.Printf("adopt: %s: manifest updated (%d apps)\n", name, len(m.Apps))
		}
	}
	return nil
}

// comOrLpt reports the serial and parallel port names wineboot creates by default.
func comOrLpt(device string) bool {
	if len(device) != 4 {
		return false
	}
	prefix := device[:3]
	return (prefix == "com" || prefix == "lpt") && device[3] >= '1' && device[3] <= '9'
}

// --- capture ---------------------------------------------------------------

func cmdCapture(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "print actions, change nothing")
	fs.BoolVar(dryRun, "n", false, "print actions, change nothing")
	parseVerbFlags(fs, args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar capture [-n] <prefix>...")
	}

	for _, arg := range fs.Args() {
		name, err := internal.NameFromArg(arg)
		if err != nil {
			return err
		}
		prefixDir := filepath.Join(cfh.Prefixes, name)
		if !internal.IsWinePrefix(prefixDir) {
			return fmt.Errorf("%s: not a composed prefix at %s", name, prefixDir)
		}

		res, err := migrate.CaptureRegistry(cfh, migrate.CaptureRegistryOptions{
			PrefixName: name,
			PrefixDir:  prefixDir,
			DryRun:     *dryRun,
		})
		if err != nil {
			return err
		}
		if res.KeysCaptured == 0 && res.ValuesCaptured == 0 {
			fmt.Fprintf(os.Stderr, "capture: %s: nothing beyond the core, no fragment written\n", name)
			continue
		}
		if !*dryRun {
			fmt.Printf("capture: %s: %d keys, %d values -> %s\n",
				name, res.KeysCaptured, res.ValuesCaptured,
				filepath.Join(cfh.SupportPrefixesRegistries, name))
		}
	}
	return nil
}

// --- migrate-core ----------------------------------------------------------

func cmdMigrateCore(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("migrate-core", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "print actions, change nothing")
	fs.BoolVar(dryRun, "n", false, "print actions, change nothing")
	parseVerbFlags(fs, args)

	names := fs.Args()
	if len(names) == 0 {
		var err error
		if names, err = internal.AllPrefixNames(cfh); err != nil {
			return err
		}
	}

	total := 0
	for _, arg := range names {
		name, err := internal.NameFromArg(arg)
		if err != nil {
			return err
		}
		moved, err := internal.MigrateCore(cfh, name, *dryRun)
		if err != nil {
			return err
		}
		for _, mv := range moved {
			fmt.Printf("migrate-core: %s\n", mv)
			total++
		}
	}
	if total == 0 {
		fmt.Fprintln(os.Stderr, "migrate-core: nothing to do (no cores in Support/Cache/Base)")
	}
	return nil
}

// --- migrate ---------------------------------------------------------------

func cmdMigrate(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	mode := fs.String("mode", "link", "source handling after copy (link|keep|delete)")
	dryRun := fs.Bool("dry-run", false, "print actions, change nothing")
	fs.BoolVar(dryRun, "n", false, "print actions, change nothing")
	parseVerbFlags(fs, args)

	if fs.NArg() < 2 {
		return fmt.Errorf("usage: cellar migrate [--mode link|keep|delete] [-n] <src-prefix> <dest-name>")
	}
	return migrate.Prefix(cfh, fs.Arg(0), fs.Arg(1), *mode, *dryRun)
}

// --- migrate-appdata -------------------------------------------------------

func cmdMigrateAppData(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("migrate-appdata", flag.ExitOnError)
	apply := fs.Bool("apply", false, "apply changes (default is dry-run)")
	all := fs.Bool("all", false, "select all non-excluded candidates")
	list := fs.Bool("list", false, "list all candidates without migrating")
	noManifest := fs.Bool("no-manifest", false, "do not read or update manifest")
	namespace := fs.String("namespace", "", "optional subfolder under Internal/Private/Public")
	wineUser := fs.String("user", "", "Wine username under drive_c/users")
	var only, exclude, scopes multiFlag
	fs.Var(&only, "only", "migrate specific app name (repeatable)")
	fs.Var(&exclude, "exclude", "exclude glob pattern (repeatable)")
	fs.Var(&scopes, "scope", "scope to scan: local, local-low, roaming, program-data (repeatable)")
	parseVerbFlags(fs, args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar migrate-appdata [options] <prefix>")
	}
	return migrate.AppData(cfh, migrate.AppDataOptions{
		PrefixArg:  fs.Arg(0),
		Apply:      *apply,
		All:        *all,
		List:       *list,
		NoManifest: *noManifest,
		Namespace:  *namespace,
		WineUser:   *wineUser,
		Only:       only,
		Exclude:    exclude,
		Scopes:     scopes,
	})
}

// --- registry --------------------------------------------------------------

func cmdRegistry(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: cellar registry <parse|canon|diff|fold|merge|absorb> ...")
	}

	switch args[0] {
	case "parse":
		if len(args) < 2 {
			return fmt.Errorf("usage: cellar registry parse <file>")
		}
		reg, err := registry.ParseFile(args[1])
		if err != nil {
			return err
		}
		nvals := 0
		for _, k := range reg.Keys {
			nvals += len(k.Values)
		}
		fmt.Printf("file:   %s\narch:   %s\nkeys:   %d\nvalues: %d\n", args[1], reg.Arch, len(reg.Keys), nvals)
		return nil

	case "canon":
		fs := flag.NewFlagSet("registry canon", flag.ExitOnError)
		out := fs.String("out", "", "output file (default stdout)")
		parseVerbFlags(fs, args[1:])
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: cellar registry canon [--out <path>] <file>")
		}
		reg, err := registry.ParseFile(fs.Arg(0))
		if err != nil {
			return err
		}
		text := reg.Dump()
		if *out != "" {
			return os.WriteFile(*out, []byte(text), 0o644)
		}
		fmt.Print(text)
		return nil

	case "diff":
		fs := flag.NewFlagSet("registry diff", flag.ExitOnError)
		var rootSpecs multiFlag
		fs.Var(&rootSpecs, "root", "registry root e.g. HKLM/Software/App (repeatable)")
		limit := fs.Int("limit", 20, "max items to print per category")
		parseVerbFlags(fs, args[1:])
		if fs.NArg() < 2 {
			return fmt.Errorf("usage: cellar registry diff --root <HKLM/...> <a> <b>")
		}
		roots, err := registry.ParseRoots(rootSpecs)
		if err != nil {
			return err
		}
		a, err := registry.ParseFile(fs.Arg(0))
		if err != nil {
			return err
		}
		b, err := registry.ParseFile(fs.Arg(1))
		if err != nil {
			return err
		}
		res := registry.Diff(a, b, roots, roots[0].Scope)
		fmt.Printf("added keys:    %d\nremoved keys:  %d\nvalue changes: %d\n",
			len(res.AddedKeys), len(res.RemovedKeys), len(res.Changes))
		for _, k := range res.AddedKeys[:min(len(res.AddedKeys), *limit)] {
			fmt.Printf("  + key   %s\n", k)
		}
		for _, k := range res.RemovedKeys[:min(len(res.RemovedKeys), *limit)] {
			fmt.Printf("  - key   %s\n", k)
		}
		for _, ch := range res.Changes[:min(len(res.Changes), *limit)] {
			name := ch.Name
			if name == "" {
				name = "@"
			}
			fmt.Printf("  ~ %-9s %s :: %s\n", ch.Kind, ch.Key, name)
		}
		return nil

	case "fold":
		fs := flag.NewFlagSet("registry fold", flag.ExitOnError)
		baselinePath := fs.String("baseline", "", "baseline .reg")
		currentPath := fs.String("current", "", "current .reg")
		out := fs.String("out", "", "output fragment path")
		var rootSpecs multiFlag
		fs.Var(&rootSpecs, "root", "registry root (repeatable)")
		parseVerbFlags(fs, args[1:])
		if *baselinePath == "" || *currentPath == "" {
			return fmt.Errorf("usage: cellar registry fold --baseline <path> --current <path> --root <HKLM/...> [--out <path>]")
		}
		roots, err := registry.ParseRoots(rootSpecs)
		if err != nil {
			return err
		}
		base, err := registry.ParseFile(*baselinePath)
		if err != nil {
			return err
		}
		cur, err := registry.ParseFile(*currentPath)
		if err != nil {
			return err
		}
		frag, _ := registry.Fold(base, cur, roots, roots[0].Scope)
		text := frag.Dump()
		if *out != "" {
			return os.WriteFile(*out, []byte(text), 0o644)
		}
		fmt.Print(text)
		return nil

	case "merge":
		fs := flag.NewFlagSet("registry merge", flag.ExitOnError)
		apply := fs.Bool("apply", false, "write changes to prefix hive")
		prune := fs.Bool("prune", false, "also delete keys and values the fragment does not mention")
		var rootSpecs multiFlag
		fs.Var(&rootSpecs, "root", "registry root (repeatable)")
		parseVerbFlags(fs, args[1:])
		if fs.NArg() < 2 {
			return fmt.Errorf("usage: cellar registry merge --root <HKLM/...> [--apply] [--prune] <fragment> <prefix.reg>")
		}
		roots, err := registry.ParseRoots(rootSpecs)
		if err != nil {
			return err
		}
		scope := roots[0].Scope
		targetPath := fs.Arg(1)
		if err := registry.RequireScope(roots, scope, targetPath); err != nil {
			return err
		}
		frag, err := registry.ParseFile(fs.Arg(0))
		if err != nil {
			return err
		}
		prefix, err := registry.ParseFile(targetPath)
		if err != nil {
			return err
		}
		// Additive by default: a fragment adds its keys. Deleting everything the
		// fragment does not mention is a separate, explicit request, because
		// doing it by accident is how a one-key fragment wiped 70 keys.
		plan := registry.PlanSeed(frag, prefix, roots, scope)
		if *prune {
			prunePlan := registry.PlanMerge(frag, prefix, roots, scope)
			plan.DeleteKeys, plan.DeleteValues = prunePlan.DeleteKeys, prunePlan.DeleteValues
		}
		fmt.Printf("plan for %s\n  delete keys:   %d\n  delete values: %d\n  write values:  %d\n",
			targetPath, len(plan.DeleteKeys), len(plan.DeleteValues), len(plan.WriteValues))
		if !*prune {
			fmt.Println("  (additive; pass --prune to delete what the fragment omits)")
		}
		if !*apply {
			fmt.Println("\ndry run; pass --apply to rewrite (a .registry.bak backup is kept)")
			return nil
		}
		raw, err := os.ReadFile(targetPath)
		if err != nil {
			return err
		}
		if err := os.WriteFile(targetPath+".registry.bak", raw, 0o644); err != nil {
			return err
		}
		merged := registry.Seed(frag, prefix, roots, scope)
		if *prune {
			merged = registry.MergeInto(frag, prefix, roots, scope)
		}
		return os.WriteFile(targetPath, []byte(merged.Dump()), 0o644)

	case "absorb":
		fs := flag.NewFlagSet("registry absorb", flag.ExitOnError)
		basePath := fs.String("base", "", "baseline .reg")
		curPath := fs.String("current", "", "session upper .reg")
		fragPath := fs.String("fragment", "", "app fragment to update")
		var ignores multiFlag
		fs.Var(&ignores, "ignore", "subtree to ignore (repeatable)")
		parseVerbFlags(fs, args[1:])
		if *basePath == "" || *curPath == "" || *fragPath == "" {
			return fmt.Errorf("usage: cellar registry absorb --base <path> --current <path> --fragment <path> [--ignore <subtree>]")
		}
		base, err := registry.ParseFile(*basePath)
		if err != nil {
			return err
		}
		cur, err := registry.ParseFile(*curPath)
		if err != nil {
			return err
		}
		frag, err := registry.ParseFile(*fragPath)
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
		stats := registry.Absorb(base, cur, frag, append(registry.DefaultIgnores, ignores...))
		touched := stats.KeysAdded + stats.KeysRemoved + stats.Values
		if touched > 0 {
			if err := os.MkdirAll(filepath.Dir(*fragPath), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(*fragPath, []byte(frag.Dump()), 0o644); err != nil {
				return err
			}
		}
		label := "no registry change"
		if touched > 0 {
			label = filepath.Base(*fragPath)
		}
		fmt.Printf("%s: +%d keys, -%d keys, %d values (%d noise skipped)\n",
			label, stats.KeysAdded, stats.KeysRemoved, stats.Values, stats.Ignored)
		return nil

	default:
		return fmt.Errorf("unknown registry subcommand %q", args[0])
	}
}

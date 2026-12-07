package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"Cellar/internal"
	"Cellar/internal/compose"
	"Cellar/internal/migrate"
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

func main() {
	if err := dispatch(os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "cellar: %v\n", err)
		os.Exit(1)
	}
}

func dispatch(argv []string) error {
	winRoot := os.Getenv("WIN_ROOT")
	if winRoot == "" {
		winRoot = "/Windows"
	}
	cfh := internal.NewCellarFH(winRoot)

	// Allow direct multicall invocation via symlink (e.g. ln -s cellar compose)
	invoked := filepath.Base(argv[0])
	switch invoked {
	case "new", "compose", "run", "status", "verify", "sync", "import", "migrate", "migrate-appdata", "registry":
		return runSubcommand(cfh, invoked, argv[1:])
	}

	if len(argv) < 2 {
		printUsage()
		return nil
	}

	switch argv[1] {
	case "-h", "--help", "help":
		printUsage()
		return nil
	default:
		return runSubcommand(cfh, argv[1], argv[2:])
	}
}

func runSubcommand(cfh internal.CellarFH, cmd string, args []string) error {
	switch cmd {
	case "new":
		return cmdNew(cfh, args)
	case "compose":
		return cmdCompose(cfh, args)
	case "run":
		return cmdRun(cfh, args)
	case "status":
		return cmdStatus(cfh, args)
	case "verify":
		return cmdVerify(cfh, args)
	case "sync":
		return cmdSync(cfh, args)
	case "import":
		return cmdImport(cfh, args)
	case "migrate":
		return cmdMigrate(cfh, args)
	case "migrate-appdata":
		return cmdMigrateAppData(cfh, args)
	case "registry":
		return cmdRegistry(args)
	case "__mount-session": // Internal use only
		return run.MountSession(args)
	case "__wine-flush":
		return run.FlushWine(args)
	default:
		printUsage()
		return fmt.Errorf("unknown subcommand %q", cmd)
	}
}

func printUsage() {
	fmt.Fprint(os.Stderr, `usage: cellar <command> [options]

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
  registry          inspect, diff, fold, absorb, or merge Wine .reg hives
`)
}

// --- new -------------------------------------------------------------------

func cmdNew(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	runner := fs.String("runner", "", "runner path relative to /Windows")
	force := fs.Bool("force", false, "overwrite existing manifest")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar new [--runner <rel>] [--force] <name>")
	}

	name, argErr := internal.NameFromArg(fs.Arg(0))
	if argErr != nil {
		return argErr
	}
	manifest := internal.NewManifest(cfh, name, *runner)

	if err := os.MkdirAll(cfh.Manifests, 0o755); err != nil {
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
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar compose [-n|--dry-run] [--refresh] [--rebuild] <name>")
	}
	return compose.Run(cfh, compose.Options{
		Name:    fs.Arg(0),
		DryRun:  *dryRun,
		Refresh: *refresh,
		Rebuild: *rebuild,
	})
}

// --- run -------------------------------------------------------------------

func cmdRun(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "print bwrap command without executing")
	fs.BoolVar(dryRun, "n", false, "print bwrap command without executing")
	noOverlay := fs.Bool("no-overlay", false, "run directly against prefix without overlayfs")
	_ = fs.Parse(args)

	if len(fs.Args()) < 1 {
		return fmt.Errorf("usage: cellar run [-n|--dry-run] [--no-overlay] <prefix> [app] [-- app-args...]")
	}

	// Options come first: the flag package stops at the first positional, so
	// `cellar run <prefix> <app> -n` passes -n to the application rather than
	// dry-running. An explicit "--" separates the prefix and app from arguments
	// meant for the app; it is a separator here, not something the app receives.
	positional := fs.Args()
	var explicit []string
	if i := slices.Index(positional, "--"); i >= 0 {
		positional, explicit = positional[:i], positional[i+1:]
	}

	appName := ""
	extra := explicit
	if len(positional) >= 2 {
		appName = positional[1]
		extra = append(append([]string(nil), positional[2:]...), explicit...)
	}
	return run.Run(cfh, run.Options{
		Name:      positional[0],
		App:       appName,
		Args:      extra,
		DryRun:    *dryRun,
		NoOverlay: *noOverlay,
	})
}

// --- status ----------------------------------------------------------------

func cmdStatus(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	noSizes := fs.Bool("no-sizes", false, "skip calculating directory sizes")
	appsView := fs.Bool("apps", false, "show installed applications view")
	_ = fs.Parse(args)

	return status.Run(cfh, status.Options{
		Names:    fs.Args(),
		NoSizes:  *noSizes,
		AppsView: *appsView,
	})
}

// --- verify ----------------------------------------------------------------

func cmdVerify(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	strict := fs.Bool("strict", false, "treat warnings as failures")
	deep := fs.Bool("deep", false, "also scan each prefix for dangling symlinks")
	_ = fs.Parse(args)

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

	_ = fs.Parse(args)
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
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: cellar import [--name <name>] [--move link|keep|delete] [--force] [-n] <prefix-path-or-name>")
	}
	return migrate.Import(cfh, migrate.ImportOptions{
		SourcePrefix: fs.Arg(0),
		Name:         *name,
		Mode:         *moveMode,
		Force:        *force,
		DryRun:       *dryRun,
	})
}

// --- migrate ---------------------------------------------------------------

func cmdMigrate(cfh internal.CellarFH, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	mode := fs.String("mode", "link", "source handling after copy (link|keep|delete)")
	dryRun := fs.Bool("dry-run", false, "print actions, change nothing")
	fs.BoolVar(dryRun, "n", false, "print actions, change nothing")
	_ = fs.Parse(args)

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
	fs.Var(&scopes, "scope", "scope to scan: local, roaming, program-data (repeatable)")
	_ = fs.Parse(args)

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
		_ = fs.Parse(args[1:])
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
		_ = fs.Parse(args[1:])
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
		_ = fs.Parse(args[1:])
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
		var rootSpecs multiFlag
		fs.Var(&rootSpecs, "root", "registry root (repeatable)")
		_ = fs.Parse(args[1:])
		if fs.NArg() < 2 {
			return fmt.Errorf("usage: cellar registry merge --root <HKLM/...> [--apply] <fragment> <prefix.reg>")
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
		plan := registry.PlanMerge(frag, prefix, roots, scope)
		fmt.Printf("plan for %s\n  delete keys:   %d\n  delete values: %d\n  write values:  %d\n",
			targetPath, len(plan.DeleteKeys), len(plan.DeleteValues), len(plan.WriteValues))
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
		merged := registry.MergeInto(frag, prefix, roots, scope)
		return os.WriteFile(targetPath, []byte(merged.Dump()), 0o644)

	case "absorb":
		fs := flag.NewFlagSet("registry absorb", flag.ExitOnError)
		basePath := fs.String("base", "", "baseline .reg")
		curPath := fs.String("current", "", "session upper .reg")
		fragPath := fs.String("fragment", "", "app fragment to update")
		var ignores multiFlag
		fs.Var(&ignores, "ignore", "subtree to ignore (repeatable)")
		_ = fs.Parse(args[1:])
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

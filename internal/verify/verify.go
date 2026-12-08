package verify

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"Cellar/internal"
)

type Options struct {
	Names  []string
	Strict bool
	Deep   bool
}

// Run checks pool invariants, manifests, runners, apps, components,
// AppData links, and sandbox paths. Returns a non-nil error if checks fail.
func Run(cfh internal.CellarFH, opts Options) error {
	names := opts.Names
	if len(names) == 0 {
		var err error
		names, err = internal.AllPrefixNames(cfh)
		if err != nil {
			return err
		}
	} else {
		var err error
		for i, arg := range names {
			names[i], err = internal.NameFromArg(arg)
			if err != nil {
				return err
			}
		}
	}

	var warnings, failures int
	poolWarn := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "verify: WARN "+format+"\n", args...)
		warnings++
	}
	poolFail := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "verify: FAIL "+format+"\n", args...)
		failures++
	}

	// The Cellar File Hierarchy is the pool's shape, so a missing piece is worth
	// saying out loud: the fix is "any writing verb will put it back", but nothing
	// should have to guess that a pool is missing its Profile directory.
	if missing := internal.MissingPoolDirs(cfh); len(missing) > 0 {
		shown := missing
		suffix := ""
		if len(shown) > 3 {
			shown = shown[:3]
			suffix = fmt.Sprintf(", and %d more", len(missing)-3)
		}
		poolWarn("%d Cellar File Hierarchy directories missing: %s%s (compose, import, adopt or run will create them)",
			len(missing), strings.Join(shown, ", "), suffix)
	}

	verifyPoolInvariants(cfh, poolWarn, poolFail)

	if len(names) == 0 {
		fmt.Fprintln(os.Stderr, "verify: no prefixes or manifests found")
	} else {
		for _, name := range names {
			prefix := filepath.Join(cfh.Prefixes, name)
			conf, err := internal.ResolveManifestPath(cfh, name)
			if err != nil {
				if internal.DirExists(prefix) {
					poolWarn("%s: no manifest (run import)", name)
				} else {
					poolFail("%s: no manifest or prefix", name)
				}
				continue
			}

			w, f := verifyPrefix(cfh, name, conf, prefix, opts.Deep)
			warnings += w
			failures += f
		}
	}

	fmt.Fprintf(os.Stderr, "verify: summary: warnings=%d failures=%d\n", warnings, failures)
	if failures > 0 {
		return fmt.Errorf("%d failure(s)", failures)
	}
	if opts.Strict && warnings > 0 {
		return fmt.Errorf("%d warning(s) under --strict", warnings)
	}
	return nil
}

func verifyPoolInvariants(cfh internal.CellarFH, poolWarn, poolFail func(string, ...any)) {
	if st, err := os.Lstat(cfh.User); err != nil {
		poolFail("%s is missing or not a directory", cfh.User)
	} else if st.Mode()&os.ModeSymlink != 0 {
		poolFail("%s is a symlink; run cannot mount on it", cfh.User)
	} else if !st.IsDir() {
		poolFail("%s is missing or not a directory", cfh.User)
	}

	for _, d := range []string{cfh.System, cfh.Applications, cfh.Support, cfh.SupportApplications} {
		if !internal.DirExists(d) {
			poolWarn("missing pool dir: %s", d)
		}
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dotWine := filepath.Join(home, ".wine")
		if st, err := os.Lstat(dotWine); err == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				tgt, _ := os.Readlink(dotWine)
				poolFail("%s is a symlink (target: %s); remove it", dotWine, tgt)
			} else {
				poolWarn("stray %s exists (outside Cellar); delete it or keep it as scratch", dotWine)
			}
		}
		guard := filepath.Join(home, ".local/bin/wine")
		if st, err := os.Stat(guard); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			poolWarn("%s guard is missing; bare wine can use ~/.wine", guard)
		}
	}
}

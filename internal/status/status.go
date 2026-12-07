package status

import (
	"fmt"

	"Cellar/internal"
)

type Options struct {
	Names     []string
	NoSizes   bool
	AppsView  bool
	Porcelain bool
}

// Run inspects the Cellar pool and prints either a per-prefix summary table
// (with pool disk usage), an inverted app-to-prefix ownership map, or the
// porcelain form of either.
func Run(cfh internal.CellarFH, opts Options) error {
	if opts.Porcelain && opts.NoSizes {
		return fmt.Errorf("--porcelain always reports sizes; drop --no-sizes")
	}

	names, err := resolveNames(cfh, opts.Names)
	if err != nil {
		return err
	}

	if opts.AppsView {
		apps := probeApps(cfh, names)
		if opts.Porcelain {
			renderPorcelainApps(apps)
		} else {
			renderApps(apps)
		}
		return nil
	}

	if warn := checkUserDir(cfh); warn != "" {
		renderWarning(warn)
	}

	prefixes := probePrefixes(cfh, names, !opts.NoSizes)
	if opts.Porcelain {
		renderPorcelainPrefixes(prefixes)
		return nil
	}

	var pools []PoolUsage
	if !opts.NoSizes {
		pools = probePools(cfh)
	}

	renderPrefixes(prefixes, pools, !opts.NoSizes)
	return nil
}

func resolveNames(cfh internal.CellarFH, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return internal.AllPrefixNames(cfh)
	}
	out := make([]string, len(raw))
	for i, arg := range raw {
		name, err := internal.NameFromArg(arg)
		if err != nil {
			return nil, err
		}
		out[i] = name
	}
	return out, nil
}

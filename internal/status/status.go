package status

import "Cellar/internal"

type Options struct {
	Names    []string
	NoSizes  bool
	AppsView bool
}

// Run inspects the Cellar pool and prints either a per-prefix summary table
// (with pool disk usage) or an inverted app-to-prefix ownership map.
func Run(cfh internal.CellarFH, opts Options) error {
	names, err := resolveNames(cfh, opts.Names)
	if err != nil {
		return err
	}

	if opts.AppsView {
		apps := probeApps(cfh, names)
		renderApps(apps)
		return nil
	}

	if warn := checkUserDir(cfh); warn != "" {
		renderWarning(warn)
	}

	prefixes := probePrefixes(cfh, names, !opts.NoSizes)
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

package status

import (
	"fmt"
	"os"
	"strings"
)

// Column layout for the prefix table. Kept as constants so the header and the
// rows cannot drift apart, and so tests can assert on a header without
// duplicating the format string.
const (
	prefixHeaderFormat = "  %-14s %-6s %-9s %-4s %-7s %-6s %-12s %s\n"
	prefixRowFormat    = "  %-14s %-6s %-9s %-4d %-7d %-6s %-12s %s\n"
	poolRowFormat      = "  %-44s %s\n"
	appRowFormat       = "  %-32s %s \n"
)

// renderPrefixes writes the per-prefix table, then the pool usage summary.
//
// The table is data and goes to stdout; the "pool usage:" label and the caveat
// below it are commentary and go to stderr, so `cellar status | ...` stays a
// clean stream.
func renderPrefixes(prefixes []PrefixReport, pools []PoolUsage, includeSizes bool) {
	fmt.Printf(prefixHeaderFormat, "PREFIX", "ARCH", "MODE", "APPS", "APPDATA", "SIZE", "STATE", "RUNNER")
	for _, p := range prefixes {
		fmt.Printf(prefixRowFormat,
			p.Name, p.Arch, p.Mode, p.AppCount, p.AppDataCount, p.Size, p.State, p.Runner)
	}

	if !includeSizes || len(pools) == 0 {
		return
	}
	fmt.Fprintln(os.Stderr, "status: pool usage:")
	for _, p := range pools {
		fmt.Printf(poolRowFormat, p.RelPath, p.Size)
	}
	fmt.Fprintln(os.Stderr, "status: sizes are apparent; shared hardlinks are counted once per tree")
}

// renderApps writes the inverted app -> prefix ownership map.
func renderApps(apps []AppOwnership) {
	if len(apps) == 0 {
		fmt.Fprintln(os.Stderr, "status: no apps declared in any manifest")
		return
	}
	fmt.Printf(appRowFormat, "APP", "PROVIDED BY (source)")
	for _, a := range apps {
		fmt.Printf(appRowFormat, a.App, strings.Join(a.Sources, " "))
	}
}

// renderWarning reports a host-side problem that would break `run`.
func renderWarning(msg string) {
	fmt.Fprintf(os.Stderr, "status: WARN %s\n", msg)
}

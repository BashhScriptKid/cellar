package status

import (
	"fmt"
	"os"
	"strconv"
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

// Porcelain output is one record per line, tab-separated, no header, no column
// padding, no human units and nothing on stdout but records:
//
//	status --porcelain         name arch mode apps appdata size_bytes state runner
//	status --porcelain --apps  app prefix kind
//
// Sizes are bytes so a consumer never parses "907.9M"; the human table keeps
// the formatted form. The field order is part of the interface — changing it
// means changing the documented order in the README in the same commit.
func renderPorcelainPrefixes(prefixes []PrefixReport) {
	for _, p := range prefixes {
		fmt.Println(strings.Join([]string{
			porcelainField(p.Name),
			porcelainField(p.Arch),
			porcelainField(p.Mode),
			strconv.Itoa(p.AppCount),
			strconv.Itoa(p.AppDataCount),
			strconv.FormatInt(p.SizeBytes, 10),
			porcelainField(p.State),
			porcelainField(p.Runner),
		}, "\t"))
	}
}

func renderPorcelainApps(apps []AppOwnership) {
	for _, a := range apps {
		for _, src := range a.Sources {
			fmt.Println(strings.Join([]string{
				porcelainField(a.App),
				porcelainField(src.Prefix),
				porcelainField(src.Kind),
			}, "\t"))
		}
	}
}

// porcelainField escapes the characters that would otherwise break the "one
// record per line, tab separated" contract. App names and Wine paths are
// free-form, so this is not hypothetical.
func porcelainField(s string) string {
	if !strings.ContainsAny(s, "\\\t\n\r") {
		return s
	}
	return strings.NewReplacer(
		`\`, `\\`,
		"\t", `\t`,
		"\n", `\n`,
		"\r", `\r`,
	).Replace(s)
}

// renderApps writes the inverted app -> prefix ownership map.
func renderApps(apps []AppOwnership) {
	if len(apps) == 0 {
		fmt.Fprintln(os.Stderr, "status: no apps declared in any manifest")
		return
	}
	fmt.Printf(appRowFormat, "APP", "PROVIDED BY (source)")
	for _, a := range apps {
		fmt.Printf(appRowFormat, a.App, strings.Join(describeSources(a.Sources), " "))
	}
}

// describeSources renders ownership as "prefix(kind)" for the human view.
func describeSources(sources []Ownership) []string {
	out := make([]string, len(sources))
	for i, src := range sources {
		out[i] = src.Prefix + "(" + src.Kind + ")"
	}
	return out
}

// renderWarning reports a host-side problem that would break `run`.
func renderWarning(msg string) {
	fmt.Fprintf(os.Stderr, "status: WARN %s\n", msg)
}

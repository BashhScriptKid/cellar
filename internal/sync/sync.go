package sync

import (
	"fmt"
	"os"
	"strings"

	"Cellar/internal"
	"Cellar/internal/compose"
)

var DefaultExtensions = []string{
	"dll", "exe", "sys", "drv", "ocx", "cpl",
	"msi", "ttf", "otf", "ttc", "fon", "tlb",
}

type Options struct {
	Apply           bool
	Verbose         bool
	Dedupe          bool
	IncludeApps     bool
	IncludeDotnet   bool
	IncludeWinSxS   bool
	IncludeFonts    bool
	RefreshPrefixes bool
	MinSize         int64
	Extensions      []string
}

func DefaultOptions() Options {
	return Options{
		Dedupe:          true,
		IncludeApps:     true,
		RefreshPrefixes: true,
		MinSize:         4096,
		Extensions:      append([]string(nil), DefaultExtensions...),
	}
}

func Run(cfh internal.CellarFH, opts Options) error {
	if opts.MinSize < 0 {
		return fmt.Errorf("--min-size must be >= 0")
	}
	exts := normalizeExtensions(opts.Extensions)
	if opts.Dedupe && len(exts) == 0 {
		return fmt.Errorf("--extensions must not be empty")
	}

	if opts.IncludeDotnet || opts.IncludeWinSxS || opts.IncludeFonts {
		fmt.Fprintln(os.Stderr, "sync: WARN deduping prefix system trees; hardlinks couple in-place updates")
	}

	if opts.RefreshPrefixes {
		if err := refreshPrefixes(cfh, opts); err != nil {
			return err
		}
	}

	var stats dedupeStats
	if opts.Dedupe {
		var err error
		stats, err = runDedupe(cfh, opts, exts)
		if err != nil {
			return err
		}
	}

	fmt.Fprintf(os.Stderr, "sync: dedupe: files=%d groups=%d linked=%d reclaimed=%d MiB\n",
		stats.files, stats.groups, stats.linked, stats.saved/(1024*1024))
	if !opts.Apply {
		fmt.Fprintln(os.Stderr, "sync: dry run; pass --apply to make changes")
	}
	return nil
}

func refreshPrefixes(cfh internal.CellarFH, opts Options) error {
	names, err := internal.AllPrefixNames(cfh)
	if err != nil {
		return err
	}

	for _, name := range names {
		conf, err := internal.ResolveManifestPath(cfh, name)
		if err != nil {
			continue
		}
		m, err := internal.LoadManifest(conf)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sync: WARN manifest %s failed to load: %v\n", name, err)
			continue
		}
		if m.Launcher != "" {
			fmt.Fprintf(os.Stderr, "sync: prefix %s: launcher-managed, skipped\n", name)
			continue
		}
		if !manifestHasPayload(m) {
			if opts.Verbose {
				fmt.Fprintf(os.Stderr, "sync: prefix %s: no payload, skipped\n", name)
			}
			continue
		}

		fmt.Fprintf(os.Stderr, "sync: refreshing prefix %s\n", name)
		// Adjust Compose call signature to match your internal/compose.go
		if err := compose.Run(cfh, compose.Options{
			Name:    name,
			Refresh: true,
			DryRun:  !opts.Apply,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "sync: WARN compose %s failed: %v\n", name, err)
		}
	}
	return nil
}

func manifestHasPayload(m internal.Manifest) bool {
	return len(m.Apps) > 0 ||
		len(m.AppData) > 0 ||
		len(m.Fonts) > 0 ||
		m.DXVK != "" ||
		m.VKD3D != "" ||
		m.VCXX != "" ||
		m.Mono != "" ||
		m.Gecko != "" ||
		m.Dotnet != ""
}

func normalizeExtensions(raw []string) map[string]struct{} {
	out := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		for _, part := range strings.FieldsFunc(item, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t'
		}) {
			ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(part), "."))
			if ext != "" {
				out["."+ext] = struct{}{}
			}
		}
	}
	return out
}

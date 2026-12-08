package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type DOSMapsOptions struct {
	PrefixDir string
	DryRun    bool
	// Ignore lists device letters the caller generates itself (compose's app and
	// unix drives), so they are not discovered again as if an installer made them.
	Ignore []string
}

type DOSMapEntry struct {
	Device string // normalized lowercase key without colon for TOML (e.g. "d", "e", "com1")
	Link   string // raw symlink name in dosdevices/ (e.g. "d:", "e:", "com1")
	Target string // resolved destination path
}

type DOSMapsResult struct {
	Entries []DOSMapEntry
}

// ToManifestMap converts discovered entries into a flat map[string]string
// suitable for the [dosdevices] table in a prefix TOML manifest (e.g. d = "/mnt/games").
func (r DOSMapsResult) ToManifestMap() map[string]string {
	if len(r.Entries) == 0 {
		return nil
	}
	out := make(map[string]string, len(r.Entries))
	for _, e := range r.Entries {
		out[e.Device] = e.Target
	}
	return out
}

// DOSMaps scans <prefix>/dosdevices/ for custom drive letters and device links
// beyond Wine's default c: and z: mappings. Relative targets are resolved to
// absolute paths (unless they point inside the prefix itself) so the mapping
// remains valid after prefix relocation or rebuild.
func DOSMaps(opts DOSMapsOptions) (DOSMapsResult, error) {
	var res DOSMapsResult

	dosDir := filepath.Join(opts.PrefixDir, "dosdevices")
	dirEntries, err := os.ReadDir(dosDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return res, fmt.Errorf("read dosdevices: %w", err)
	}

	absPrefix, err := filepath.Abs(opts.PrefixDir)
	if err != nil {
		absPrefix = opts.PrefixDir
	}

	ignored := make(map[string]bool, len(opts.Ignore))
	for _, key := range opts.Ignore {
		ignored[strings.ToLower(strings.TrimSuffix(key, ":"))] = true
	}

	for _, entry := range dirEntries {
		rawName := entry.Name()
		lower := strings.ToLower(rawName)

		// Skip Wine's standard drive_c and host root mappings.
		if lower == "c:" || lower == "z:" {
			continue
		}
		if ignored[strings.TrimSuffix(lower, ":")] {
			continue
		}

		fullPath := filepath.Join(dosDir, rawName)
		info, err := os.Lstat(fullPath)
		if err != nil {
			return res, err
		}

		// dosdevices/ entries are symlinks; ignore stray regular files.
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}

		rawTarget, err := os.Readlink(fullPath)
		if err != nil {
			return res, fmt.Errorf("readlink %s: %w", fullPath, err)
		}

		resolved := rawTarget
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Clean(filepath.Join(dosDir, resolved))
		}

		// Skip relative mappings pointing back into the prefix's own drive_c
		// unless it's a custom subst drive; normalize external paths cleanly.
		if absTarget, absErr := filepath.Abs(resolved); absErr == nil {
			resolved = absTarget
		}

		// Skip mappings pointing inside the prefix itself (e.g. subst drives into
		// drive_c), since those paths don't survive relocation or --rebuild.
		if resolved == absPrefix || strings.HasPrefix(resolved, absPrefix+string(os.PathSeparator)) {
			if opts.DryRun {
				fmt.Fprintf(os.Stderr, "+ skip dosdevice %s -> %s (inside prefix)\n", rawName, resolved)
			} else {
				fmt.Fprintf(os.Stderr, "Skipping dosdevice %s -> %s (inside prefix)\n", rawName, resolved)
			}
			continue
		}

		// Ignore broken/dangling default serial device stubs (e.g. /dev/ttyS0)
		// if the target device doesn't exist on the host.
		if strings.HasPrefix(lower, "com") || strings.HasPrefix(lower, "lpt") {
			if _, statErr := os.Stat(resolved); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
		}

		// Normalize "d:" -> "d" for clean TOML keys (`d = "/mnt/iso"`),
		// while keeping device names like "com1" intact.
		key := strings.TrimSuffix(lower, ":")

		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "+ record dosdevice %s (%s) -> %s\n", key, rawName, resolved)
		}

		res.Entries = append(res.Entries, DOSMapEntry{
			Device: key,
			Link:   lower,
			Target: resolved,
		})
	}

	sort.Slice(res.Entries, func(i, j int) bool {
		return res.Entries[i].Device < res.Entries[j].Device
	})

	return res, nil
}

// ApplyDOSMaps recreates custom [dosdevices] symlinks from the prefix manifest
// during compose or compose --rebuild.
func ApplyDOSMaps(prefixDir string, dosDevices map[string]string, dryRun bool) error {
	if len(dosDevices) == 0 {
		return nil
	}

	dosDir := filepath.Join(prefixDir, "dosdevices")
	if !dryRun {
		if err := os.MkdirAll(dosDir, 0o755); err != nil {
			return err
		}
	}

	keys := make([]string, 0, len(dosDevices))
	for k := range dosDevices {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, rawKey := range keys {
		target := dosDevices[rawKey]
		linkName := normalizeDOSDeviceName(rawKey)
		if linkName == "" || linkName == "c:" || linkName == "z:" {
			continue
		}

		linkPath := filepath.Join(dosDir, linkName)

		if info, err := os.Lstat(linkPath); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				if cur, readErr := os.Readlink(linkPath); readErr == nil && cur == target {
					continue
				}
			}
			if !dryRun {
				if err := os.Remove(linkPath); err != nil {
					return err
				}
			}
		}

		if dryRun {
			fmt.Fprintf(os.Stderr, "+ symlink %s -> %s\n", linkPath, target)
			continue
		}
		if err := os.Symlink(target, linkPath); err != nil {
			return fmt.Errorf("symlink %s -> %s: %w", linkPath, target, err)
		}
	}

	return nil
}

func normalizeDOSDeviceName(key string) string {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return ""
	}
	// Single drive letter ("d" or "d:") -> "d:"
	stripped := strings.TrimSuffix(k, ":")
	if len(stripped) == 1 && stripped[0] >= 'a' && stripped[0] <= 'z' {
		return stripped + ":"
	}
	return stripped
}

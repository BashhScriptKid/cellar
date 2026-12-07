package internal

import (
	"fmt"
	"os"
	"path/filepath"
)

// coreHives is the fixed pair a prefix keeps: the two hives compose snapshots.
var coreHives = []string{"system", "user"}

// MigrateCore moves cores out of the legacy Support/Cache/Base location into
// Support/Prefixes/Core, where state belongs.
//
// It touches only files inside Support/: a prefix and its AppData are never
// read, written or moved. A prefix with no legacy core (osu, which is
// launcher-managed and never folded) is skipped and left exactly as it is.
func MigrateCore(cfh CellarFH, prefixName string, dryRun bool) (moved []string, err error) {
	for _, hive := range coreHives {
		legacy := cfh.LegacyCoreHive(prefixName, hive)
		if !FileExists(legacy) {
			continue
		}
		modern := cfh.CoreHive(prefixName, hive)
		if FileExists(modern) {
			// A real core wins; the stale copy is left for the operator to remove,
			// because deleting a hive we did not create is not ours to decide.
			continue
		}
		if dryRun {
			moved = append(moved, legacy+" -> "+modern)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(modern), 0o755); err != nil {
			return moved, err
		}
		if err := moveFile(legacy, modern); err != nil {
			return moved, fmt.Errorf("migrate core %s: %w", legacy, err)
		}
		moved = append(moved, legacy+" -> "+modern)
	}
	return moved, nil
}

// moveFile renames, falling back to copy+remove across filesystems.
func moveFile(from, to string) error {
	if err := os.Rename(from, to); err == nil {
		return nil
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		return err
	}
	if info, err := os.Stat(from); err == nil {
		if err := os.Chmod(to, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return os.Remove(from)
}

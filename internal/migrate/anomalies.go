package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"Cellar/internal"
)

type AnomaliesOptions struct {
	PrefixName string
	PrefixDir  string
	DryRun     bool
}

type AnomaliesResult struct {
	Moved   []string // relative to drive_c
	Skipped []string
}

// Anomalies sweeps whatever is left in drive_c after every other rule has run and
// moves it to Support/Prefixes/Anomalies/<prefix>/, mirroring the path.
//
// Boundary rule: the highest path that is entirely unclaimed moves as one piece,
// and a symlink goes back in its place — so anything written into that subtree
// afterwards lands in the pool too. Paths inside a scaffold container are visited
// individually, which is how a rogue C:\windows\startup.ini is caught without
// dragging windows/system32 along with it.
func Anomalies(cfh internal.CellarFH, opts AnomaliesOptions) (AnomaliesResult, error) {
	var res AnomaliesResult
	if opts.PrefixName == "" {
		opts.PrefixName = filepath.Base(opts.PrefixDir)
	}
	driveC := filepath.Join(opts.PrefixDir, "drive_c")
	root := cfh.AnomalyDir(opts.PrefixName)

	// The paths come from the same walker drift uses, so "verify says there is
	// nothing left" and "adopt has nothing left to move" cannot disagree.
	for _, rel := range internal.PendingAnomalyPaths(opts.PrefixDir) {
		if err := moveAnomaly(driveC, root, filepath.FromSlash(rel), opts.DryRun); err != nil {
			return res, err
		}
		res.Moved = append(res.Moved, rel)
	}
	sort.Strings(res.Moved)
	return res, nil
}

func moveAnomaly(driveC, root, rel string, dryRun bool) error {
	src := filepath.Join(driveC, rel)
	dst := filepath.Join(root, rel)

	if dryRun {
		fmt.Fprintf(os.Stderr, "+ move %s -> %s (symlink)\n", src, dst)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}

	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := moveDirMerge(src, dst); err != nil {
			return err
		}
	} else if err := moveFile(src, dst, info.Mode().Perm()); err != nil {
		return err
	}

	if err := os.Symlink(dst, src); err != nil {
		return fmt.Errorf("symlink %s -> %s: %w", src, dst, err)
	}
	return nil
}

// LinkAnomalies puts every swept path back. No manifest field is needed: the
// presence of a path under Anomalies/<prefix>/ is the declaration.
func LinkAnomalies(cfh internal.CellarFH, prefixName, prefixDir string, dryRun bool) error {
	root := cfh.AnomalyDir(prefixName)
	if _, err := os.ReadDir(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	driveC := filepath.Join(prefixDir, "drive_c")

	var walk func(rel string) error
	walk = func(rel string) error {
		dir := root
		if rel != "" {
			dir = filepath.Join(root, rel)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			childRel := entry.Name()
			if rel != "" {
				childRel = filepath.Join(rel, entry.Name())
			}
			if entry.IsDir() {
				// Mirror the sweep: a directory that the prefix does not have gets
				// linked whole, so writes inside it land in the pool. Only descend
				// when the prefix has a real directory there to keep.
				if canLinkWhole(filepath.Join(driveC, childRel), dryRun) {
					if err := linkOne(filepath.Join(root, childRel), filepath.Join(driveC, childRel), dryRun); err != nil {
						return err
					}
					continue
				}
				if err := walk(childRel); err != nil {
					return err
				}
				continue
			}
			if err := linkOne(filepath.Join(root, childRel), filepath.Join(driveC, childRel), dryRun); err != nil {
				return err
			}
		}
		return nil
	}
	return walk("")
}

// canLinkWhole reports whether a directory in the pool can be linked in one
// piece: the prefix has no real directory of its own there, or one that is empty.
func canLinkWhole(linkPath string, dryRun bool) bool {
	info, err := os.Lstat(linkPath)
	if err != nil {
		return true
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if !info.IsDir() {
		return false
	}
	empty, err := internal.DirIsEmpty(linkPath)
	return err == nil && empty
}

// linkOne points a drive_c path at its pool copy, replacing an empty directory or
// a stale link but never a real directory with something in it.
func linkOne(target, linkPath string, dryRun bool) error {
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if cur, readErr := os.Readlink(linkPath); readErr == nil && cur == target {
				return nil
			}
		}
		if !dryRun {
			if err := os.RemoveAll(linkPath); err != nil {
				return err
			}
		}
	}
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ mkdir -p %s\n+ symlink %s -> %s\n", filepath.Dir(linkPath), linkPath, target)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return err
	}
	return os.Symlink(target, linkPath)
}

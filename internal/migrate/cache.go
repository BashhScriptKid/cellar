package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"Cellar/internal"
)

type CacheOptions struct {
	PrefixName string
	PrefixDir  string
	WineUser   string
	DryRun     bool
}

type CacheResult struct {
	Moved   []string
	Skipped []string
}

// Cache moves the prefix's disposable state into Support/Cache/<prefix>/ and
// symlinks it back.
//
// It is cache, not state: the directory can be deleted whenever the space is
// wanted. It is externalised anyway because some of it is not really disposable —
// windows/Installer holds the MSI metadata an app needs to repair or uninstall
// itself, and that is exactly what a rebuild would otherwise take away.
func Cache(cfh internal.CellarFH, opts CacheOptions) (CacheResult, error) {
	var res CacheResult
	if opts.PrefixName == "" {
		opts.PrefixName = filepath.Base(opts.PrefixDir)
	}
	if opts.WineUser == "" {
		return res, fmt.Errorf("cache: a wine user is required to locate users/<user>/Temp")
	}

	root := cfh.CacheDir(opts.PrefixName)
	for _, rel := range internal.CachePaths(opts.WineUser) {
		src := filepath.Join(opts.PrefixDir, "drive_c", rel)
		info, err := os.Lstat(src)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return res, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			res.Skipped = append(res.Skipped, rel)
			continue
		}
		if !info.IsDir() {
			res.Skipped = append(res.Skipped, rel)
			continue
		}
		empty, err := isDirEmpty(src)
		if err != nil {
			return res, err
		}
		if empty {
			res.Skipped = append(res.Skipped, rel)
			continue
		}

		dst := filepath.Join(root, rel)
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "+ move %s -> %s (symlink)\n", src, dst)
			res.Moved = append(res.Moved, rel)
			continue
		}
		if err := moveDirMerge(src, dst); err != nil {
			return res, fmt.Errorf("externalize cache %s: %w", rel, err)
		}
		if err := os.Symlink(dst, src); err != nil {
			return res, fmt.Errorf("symlink %s -> %s: %w", src, dst, err)
		}
		res.Moved = append(res.Moved, rel)
	}
	sort.Strings(res.Moved)
	return res, nil
}

// LinkCache points every cache location at its mirror, creating the directory a
// fresh wineboot left empty (or missing) so the link has somewhere to land.
func LinkCache(cfh internal.CellarFH, prefixName, prefixDir, wineUser string, dryRun bool) error {
	if wineUser == "" {
		return nil
	}
	root := cfh.CacheDir(prefixName)
	for _, rel := range internal.CachePaths(wineUser) {
		target := filepath.Join(root, rel)
		linkPath := filepath.Join(prefixDir, "drive_c", rel)

		if info, err := os.Lstat(linkPath); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				if cur, readErr := os.Readlink(linkPath); readErr == nil && cur == target {
					continue
				}
			}
			if !dryRun {
				if err := os.RemoveAll(linkPath); err != nil {
					return err
				}
			}
		}
		if dryRun {
			fmt.Fprintf(os.Stderr, "+ mkdir -p %s\n+ symlink %s -> %s\n", target, linkPath, target)
			continue
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(target, linkPath); err != nil {
			return err
		}
	}
	return nil
}

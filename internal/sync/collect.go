package sync

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"Cellar/internal"
)

type fileCandidate struct {
	path  string
	dev   uint64
	ino   uint64
	nlink uint64
	size  int64
}

type sizeKey struct {
	dev  uint64
	size int64
}

func buildTrees(cfh internal.CellarFH, opts Options) []string {
	var trees []string
	if internal.DirExists(cfh.System) {
		trees = append(trees, cfh.System)
	}
	if opts.IncludeApps && internal.DirExists(cfh.Applications) {
		trees = append(trees, cfh.Applications)
	}

	entries, err := os.ReadDir(cfh.Prefixes)
	if err != nil {
		return trees
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(cfh.Prefixes, e.Name())
		if !internal.FileExists(filepath.Join(p, "system.reg")) {
			continue
		}
		candidates := []string{
			filepath.Join(p, "drive_c/windows/system32"),
			filepath.Join(p, "drive_c/windows/syswow64"),
		}
		if opts.IncludeDotnet {
			candidates = append(candidates,
				filepath.Join(p, "drive_c/windows/Microsoft.NET"),
				filepath.Join(p, "drive_c/windows/assembly"),
			)
		}
		if opts.IncludeWinSxS {
			candidates = append(candidates, filepath.Join(p, "drive_c/windows/winsxs"))
		}
		if opts.IncludeFonts {
			candidates = append(candidates, filepath.Join(p, "drive_c/windows/Fonts"))
		}
		for _, c := range candidates {
			if internal.DirExists(c) {
				trees = append(trees, c)
			}
		}
	}
	return trees
}

func isWineRuntimeDir(path string) bool {
	slashed := filepath.ToSlash(path)
	return strings.HasSuffix(slashed, "/lib/wine") ||
		strings.HasSuffix(slashed, "/lib32/wine") ||
		strings.HasSuffix(slashed, "/lib64/wine")
}

func isDirWritable(path string) bool {
	// W_OK == 2 on Linux
	return syscall.Access(path, 2) == nil
}

func collectTree(cfh internal.CellarFH, root string, opts Options, exts map[string]struct{}, bySize map[sizeKey][]fileCandidate) (scanned int, err error) {
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return 0, nil
	}
	rootStat, ok := rootInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("stat_t unavailable for %s", root)
	}
	rootDev := uint64(rootStat.Dev)

	var skippedRO int
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}

		if d.IsDir() {
			if uint64(st.Dev) != rootDev {
				return filepath.SkipDir // -xdev
			}
			if isWineRuntimeDir(path) {
				return filepath.SkipDir // NEVER dedupe */lib*/wine
			}
			if !isDirWritable(path) {
				skippedRO++
				return filepath.SkipDir
			}
			return nil
		}

		if !info.Mode().IsRegular() || uint64(st.Dev) != rootDev {
			return nil
		}
		if info.Size() < opts.MinSize {
			return nil
		}
		if _, match := exts[strings.ToLower(filepath.Ext(d.Name()))]; !match {
			return nil
		}

		key := sizeKey{dev: rootDev, size: info.Size()}
		bySize[key] = append(bySize[key], fileCandidate{
			path:  path,
			dev:   rootDev,
			ino:   uint64(st.Ino),
			nlink: uint64(st.Nlink),
			size:  info.Size(),
		})
		scanned++
		return nil
	})

	if opts.Verbose && skippedRO > 0 {
		rel, _ := filepath.Rel(cfh.Root, root)
		fmt.Fprintf(os.Stderr, "sync: skipped %d read-only dirs under %s\n", skippedRO, rel)
	}
	return scanned, err
}

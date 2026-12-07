package sync

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"Cellar/internal"
)

type dedupeStats struct {
	files  int
	groups int
	linked int
	saved  int64
}

type hashKey struct {
	dev  uint64
	size int64
	sum  [32]byte
}

func runDedupe(cfh internal.CellarFH, opts Options, exts map[string]struct{}) (dedupeStats, error) {
	var stats dedupeStats
	trees := buildTrees(cfh, opts)
	if len(trees) == 0 {
		return stats, fmt.Errorf("no trees to scan")
	}

	if opts.Verbose {
		for _, t := range trees {
			rel, _ := filepath.Rel(cfh.Root, t)
			fmt.Fprintf(os.Stderr, "sync: tree: %s\n", rel)
		}
	}

	extList := make([]string, 0, len(exts))
	for ext := range exts {
		extList = append(extList, strings.TrimPrefix(ext, "."))
	}
	sort.Strings(extList)
	fmt.Fprintf(os.Stderr, "sync: scanning %d trees for *.{%s} >= %d bytes\n",
		len(trees), strings.Join(extList, ","), opts.MinSize)

	bySize := make(map[sizeKey][]fileCandidate)
	for _, t := range trees {
		n, err := collectTree(cfh, t, opts, exts, bySize)
		if err != nil {
			return stats, err
		}
		stats.files += n
	}

	// Only hash files that share (device, size) with at least one other file.
	byHash := make(map[hashKey][]fileCandidate)
	for key, group := range bySize {
		if len(group) < 2 {
			continue
		}
		for _, c := range group {
			sum, err := hashFile(c.path)
			if err != nil {
				continue
			}
			hk := hashKey{dev: key.dev, size: key.size, sum: sum}
			byHash[hk] = append(byHash[hk], c)
		}
	}

	for hk, group := range byHash {
		if len(group) < 2 {
			continue
		}
		processGroup(cfh, opts, hk.size, group, &stats)
	}
	return stats, nil
}

func processGroup(cfh internal.CellarFH, opts Options, size int64, group []fileCandidate, stats *dedupeStats) {
	byIno := make(map[uint64][]fileCandidate)
	for _, c := range group {
		byIno[c.ino] = append(byIno[c.ino], c)
	}
	if len(byIno) < 2 {
		return
	}
	stats.groups++

	// Pick canonical inode: highest candidate link count first, lowest inode number tie-breaker.
	var canonIno uint64
	bestCount := -1
	for ino, items := range byIno {
		if len(items) > bestCount || (len(items) == bestCount && ino < canonIno) {
			canonIno = ino
			bestCount = len(items)
		}
	}
	canon := byIno[canonIno][0].path

	// Deterministic processing order across map keys.
	otherInos := make([]uint64, 0, len(byIno)-1)
	for ino := range byIno {
		if ino != canonIno {
			otherInos = append(otherInos, ino)
		}
	}
	sort.Slice(otherInos, func(i, j int) bool { return otherInos[i] < otherInos[j] })

	for _, ino := range otherInos {
		items := byIno[ino]
		full := items[0].nlink == uint64(len(items))
		ok := true
		for _, item := range items {
			if opts.Apply {
				if err := linkReplace(cfh, canon, item.path, opts.Verbose); err != nil {
					rel, _ := filepath.Rel(cfh.Root, item.path)
					fmt.Fprintf(os.Stderr, "sync: WARN dedupe: failed to link %s: %v\n", rel, err)
					ok = false
					continue
				}
			} else if opts.Verbose {
				relTgt, _ := filepath.Rel(cfh.Root, item.path)
				relCanon, _ := filepath.Rel(cfh.Root, canon)
				fmt.Fprintf(os.Stderr, "sync: dedupe %s -> %s\n", relTgt, relCanon)
			}
			stats.linked++
		}
		if full && ok {
			stats.saved += size
		}
	}
}

func linkReplace(cfh internal.CellarFH, canon, target string, verbose bool) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".sync.*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpPath)

	if err := os.Link(canon, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if verbose {
		rel, _ := filepath.Rel(cfh.Root, target)
		fmt.Fprintf(os.Stderr, "sync: linked %s\n", rel)
	}
	return nil
}

func hashFile(path string) ([32]byte, error) {
	var zero [32]byte
	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, err
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum, nil
}

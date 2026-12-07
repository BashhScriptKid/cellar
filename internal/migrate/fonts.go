package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"Cellar/internal"
)

var validFontExts = map[string]struct{}{
	".ttf": {},
	".otf": {},
	".ttc": {},
	".fon": {},
}

type FontsOptions struct {
	PrefixDir string
	RunnerDir string // path to Wine runner root (e.g. /Windows/System/Wine/11.18-staging-wow64)
	DryRun    bool
}

type FontsResult struct {
	Moved          []string // moved to /Windows/System/Fonts/<name> and symlinked
	Deduplicated   []string // identical file already in /Windows/System/Fonts; replaced with symlink
	SkippedBuiltin int
}

// Fonts extracts user-installed fonts from drive_c/windows/Fonts into
// Support/Fonts and replaces them with symlinks, so custom fonts survive rebuilds
// and exist once for the whole pool. Support/ rather than System/: System is the
// immutable component layer, promoted deliberately, and an extractor must not
// write there; Support/Fonts is shared payload, and sync may dedupe it.
func Fonts(cfh internal.CellarFH, opts FontsOptions) (FontsResult, error) {
	var res FontsResult

	fontsDir := filepath.Join(opts.PrefixDir, "drive_c", "windows", "Fonts")
	entries, err := os.ReadDir(fontsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return res, fmt.Errorf("read Fonts dir: %w", err)
	}

	runnerFonts := collectRunnerFonts(opts.RunnerDir)
	systemFontsDir := cfh.SupportFonts

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		lower := strings.ToLower(name)
		ext := filepath.Ext(lower)

		if _, ok := validFontExts[ext]; !ok {
			continue
		}

		// Skip Wine's built-in fonts shipped with the runner.
		if _, builtin := runnerFonts[lower]; builtin {
			res.SkippedBuiltin++
			continue
		}

		src := filepath.Join(fontsDir, name)
		info, err := os.Lstat(src)
		if err != nil {
			return res, err
		}

		// Already symlinked into System/Fonts or externally managed.
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}

		dst := filepath.Join(systemFontsDir, name)
		dedup := false

		if existingInfo, statErr := os.Lstat(dst); statErr == nil {
			// If a regular file with the same name already exists in System/Fonts,
			// compare SHA-256 digests: deduplicate exact matches, or suffix collisions.
			if existingInfo.Mode().IsRegular() {
				same, hashErr := filesMatchSHA256(src, dst)
				if hashErr != nil {
					return res, hashErr
				}
				if same {
					dedup = true
				} else {
					stem := strings.TrimSuffix(name, filepath.Ext(name))
					dst = filepath.Join(systemFontsDir, fmt.Sprintf("%s_%s%s", stem, filepath.Base(opts.PrefixDir), filepath.Ext(name)))
				}
			}
		}

		if opts.DryRun {
			if dedup {
				fmt.Fprintf(os.Stderr, "+ deduplicate %s -> %s (symlink)\n", src, dst)
				res.Deduplicated = append(res.Deduplicated, name)
			} else {
				fmt.Fprintf(os.Stderr, "+ move %s -> %s (symlink)\n", src, dst)
				res.Moved = append(res.Moved, name)
			}
			continue
		}

		if err := os.MkdirAll(systemFontsDir, 0o755); err != nil {
			return res, err
		}

		if dedup {
			if err := os.Remove(src); err != nil {
				return res, fmt.Errorf("remove duplicate font %s: %w", name, err)
			}
			if err := os.Symlink(dst, src); err != nil {
				return res, fmt.Errorf("symlink %s -> %s: %w", src, dst, err)
			}
			res.Deduplicated = append(res.Deduplicated, name)
			continue
		}

		if err := moveFile(src, dst, info.Mode().Perm()); err != nil {
			return res, fmt.Errorf("move font %s: %w", name, err)
		}

		if err := os.Symlink(dst, src); err != nil {
			return res, fmt.Errorf("symlink %s -> %s: %w", src, dst, err)
		}

		res.Moved = append(res.Moved, name)
	}

	sort.Strings(res.Moved)
	sort.Strings(res.Deduplicated)

	return res, nil
}

// LinkFonts links all shared fonts from /Windows/System/Fonts into
// drive_c/windows/Fonts during compose or compose --rebuild.
func LinkFonts(cfh internal.CellarFH, prefixDir string, dryRun bool) error {
	systemFontsDir := cfh.SupportFonts
	entries, err := os.ReadDir(systemFontsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	winFontsDir := filepath.Join(prefixDir, "drive_c", "windows", "Fonts")
	if !dryRun {
		if err := os.MkdirAll(winFontsDir, 0o755); err != nil {
			return err
		}
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if _, ok := validFontExts[strings.ToLower(filepath.Ext(name))]; !ok {
			continue
		}

		target := filepath.Join(systemFontsDir, name)
		linkPath := filepath.Join(winFontsDir, name)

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
			return err
		}
	}

	return nil
}

func collectRunnerFonts(runnerDir string) map[string]struct{} {
	builtins := make(map[string]struct{})
	if runnerDir == "" {
		return builtins
	}

	fontDir := filepath.Join(runnerDir, "share", "wine", "fonts")
	entries, err := os.ReadDir(fontDir)
	if err != nil {
		return builtins
	}
	for _, e := range entries {
		builtins[strings.ToLower(e.Name())] = struct{}{}
	}
	return builtins
}

func filesMatchSHA256(a, b string) (bool, error) {
	ha, err := hashFileSHA256(a)
	if err != nil {
		return false, err
	}
	hb, err := hashFileSHA256(b)
	if err != nil {
		return false, err
	}
	return ha == hb, nil
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

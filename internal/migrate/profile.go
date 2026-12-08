package migrate

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"Cellar/internal"
)

type ProfileOptions struct {
	PrefixName   string
	PrefixDir    string
	DryRun       bool
	IncludeEmpty bool // by default, skip empty folders created by wineboot
	// SharedName extracts into /Windows/Profile/<name>/ instead of the prefix's own
	// Profile/<prefix>/<user>/, so the directories are shared from the start rather
	// than moved there afterwards.
	SharedName string
}

type ProfileResult struct {
	Moved   []string
	Skipped []string
}

// Profile moves non-empty %USERPROFILE% directories out of drive_c/users/<user>/
// into Support/Prefixes/Profile/<prefix>/ and replaces them with symlinks so
// saves and user files survive compose --rebuild without extra manifest fields.
func Profile(cfh internal.CellarFH, opts ProfileOptions) (ProfileResult, error) {
	var res ProfileResult

	if opts.PrefixName == "" {
		opts.PrefixName = filepath.Base(opts.PrefixDir)
	}

	usersDir := filepath.Join(opts.PrefixDir, "drive_c", "users")
	entries, err := os.ReadDir(usersDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return res, fmt.Errorf("read users dir: %w", err)
	}

	profileRoot := cfh.ProfileDir(opts.PrefixName)
	shared := opts.SharedName != ""
	if shared {
		profileRoot = cfh.SharedProfileDir(opts.SharedName)
	}

	for _, u := range entries {
		userName := u.Name()
		if !u.IsDir() || internal.IsTemplateProfile(userName) {
			continue
		}

		// Any directory that is not somebody else's, not a Wine junction and not
		// empty is profile state — not only the eight folders Windows documents.
		// Cross-platform apps write dotfiles here (.config, .local, .<app>), and
		// dropping them on a rebuild is the same loss as dropping Documents.
		userHome := filepath.Join(usersDir, userName)
		dirs, err := os.ReadDir(userHome)
		if err != nil {
			return res, err
		}
		for _, d := range dirs {
			dirName := d.Name()
			if internal.IsProfileSkip(dirName) {
				continue
			}
			src := filepath.Join(userHome, dirName)

			info, err := os.Lstat(src)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return res, err
			}

			// Skip files (NTUSER.DAT and its log, ntuser.ini) and existing
			// symlinks/junctions (already externalized or Wine legacy links).
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				res.Skipped = append(res.Skipped, dirName)
				continue
			}

			if !opts.IncludeEmpty {
				empty, err := isDirEmpty(src)
				if err != nil {
					return res, err
				}
				if empty {
					res.Skipped = append(res.Skipped, dirName)
					continue
				}
			}

			dst := filepath.Join(profileRoot, userName, dirName)
			if shared {
				// A persona is flat: the profile name says whose home this is, so the
				// Windows account name adds nothing.
				dst = filepath.Join(profileRoot, dirName)
			}
			if opts.DryRun {
				fmt.Fprintf(os.Stderr, "+ move %s -> %s (symlink)\n", src, dst)
				res.Moved = append(res.Moved, dirName)
				continue
			}

			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return res, err
			}

			if err := moveDirMerge(src, dst); err != nil {
				return res, fmt.Errorf("externalize %s: %w", dirName, err)
			}

			if err := os.Symlink(dst, src); err != nil {
				return res, fmt.Errorf("symlink %s -> %s: %w", src, dst, err)
			}

			res.Moved = append(res.Moved, dirName)
		}
	}

	return res, nil
}

// LinkProfile re-attaches any externalized folders under Support/Prefixes/Profile/<prefix>/
// back into drive_c/users/<user>/ during compose or compose --rebuild.
func LinkProfile(cfh internal.CellarFH, prefixName, prefixDir string, dryRun bool) error {
	profileRoot := cfh.ProfileDir(prefixName)
	if _, err := os.ReadDir(profileRoot); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	usersDir := filepath.Join(prefixDir, "drive_c", "users")
	users, err := os.ReadDir(usersDir)
	if err != nil {
		return err
	}

	for _, u := range users {
		userName := u.Name()
		if !u.IsDir() || internal.IsTemplateProfile(userName) {
			continue
		}

		userHome := filepath.Join(usersDir, userName)
		userProfile := filepath.Join(profileRoot, userName)
		dirs, err := os.ReadDir(userProfile)
		if err != nil {
			continue
		}
		for _, pd := range dirs {
			if !pd.IsDir() {
				continue
			}
			dirName := pd.Name()
			target := filepath.Join(userProfile, dirName)
			linkPath := filepath.Join(userHome, dirName)

			if info, err := os.Lstat(linkPath); err == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					if cur, readErr := os.Readlink(linkPath); readErr == nil && cur == target {
						continue
					}
					if !dryRun {
						_ = os.Remove(linkPath)
					}
				} else if info.IsDir() {
					// A fresh wineboot creates these empty. A non-empty one means
					// something was written outside a session since the last compose
					// --refresh: say so and leave it alone, because deleting it is
					// exactly the state loss this is meant to prevent.
					empty, emptyErr := isDirEmpty(linkPath)
					if emptyErr != nil || !empty {
						fmt.Fprintf(os.Stderr, "profile: %s is not empty and not linked; leaving it (state written outside a session)\n", linkPath)
						continue
					}
					if !dryRun {
						if err := os.Remove(linkPath); err != nil {
							return err
						}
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
	}

	return nil
}

// WineUser resolves the account a prefix runs as, so callers that need
// users/<user> (Cache, AppData) agree with compose about who that is.
func WineUser(prefixDir, manifestUser string) (string, error) {
	user, _, err := resolvePrefixUser(prefixDir, "", manifestUser)
	return user, err
}

func isDirEmpty(dir string) (bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer f.Close()

	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

// moveDirMerge moves src to dst, falling back to a recursive copy+remove across
// filesystem boundaries and merging cleanly if dst already exists.
func moveDirMerge(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else if !isCrossDevice(err) {
			return err
		}
	}

	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}

	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)

		info, err := d.Info()
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(linkTarget, target)
		}

		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}

		return copyFilePreserve(path, target, info.Mode().Perm())
	})
	if err != nil {
		return err
	}

	return os.RemoveAll(src)
}

func copyFilePreserve(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func isCrossDevice(err error) bool {
	var linkErr *os.LinkError
	return errors.As(err, &linkErr) && errors.Is(linkErr.Err, syscall.EXDEV)
}

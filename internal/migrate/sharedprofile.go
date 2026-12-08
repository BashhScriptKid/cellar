package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"Cellar/internal"
)

// SharedProfiles lists the personas under /Windows/Profile/, each with the
// directories it presents.
type SharedProfile struct {
	Name string
	Dirs []string
}

type SharedOptions struct {
	PrefixName  string
	PrefixDir   string
	WineUser    string
	ProfileName string
	DryRun      bool
}

type SharedResult struct {
	Linked   []string
	Warned   []string
	Conflict []string
}

// ProfileDirs lists what a persona presents: every directory directly under
// /Windows/Profile/<name>/.
//
// Empty counts. A persona is created empty on purpose — `cellar profile new work
// Documents` — and its whole job is to be the directory an app writes into later.
// Requiring content first would leave the prefix running with its own real
// directory, so the first save would land outside the pool.
func ProfileDirs(cfh internal.CellarFH, name string) ([]string, error) {
	root := cfh.SharedProfileDir(name)
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		dirs = append(dirs, e.Name())
	}
	sort.Strings(dirs)
	return dirs, nil
}

// ListSharedProfiles returns every persona in the pool.
func ListSharedProfiles(cfh internal.CellarFH) ([]SharedProfile, error) {
	entries, err := os.ReadDir(cfh.Profile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []SharedProfile
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		dirs, err := ProfileDirs(cfh, e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, SharedProfile{Name: e.Name(), Dirs: dirs})
	}
	return out, nil
}

// LinkSharedProfile points a prefix's home directories at a shared persona.
//
// The declaration is the directory existing, as everywhere else in the pool: a
// persona presents exactly the non-empty directories it holds. Two prefixes can
// name the same persona — that is the feature — but a prefix's own extracted copy
// and a persona cannot both claim one directory, because then the same file has
// two homes and whichever wrote last wins silently.
func LinkSharedProfile(cfh internal.CellarFH, opts SharedOptions) (SharedResult, error) {
	var res SharedResult
	if opts.ProfileName == "" {
		return res, nil
	}
	if opts.WineUser == "" {
		return res, fmt.Errorf("shared profile: a wine user is required")
	}

	dirs, err := ProfileDirs(cfh, opts.ProfileName)
	if err != nil {
		return res, err
	}
	if len(dirs) == 0 {
		res.Warned = append(res.Warned, fmt.Sprintf("profile %q is empty: nothing to present", opts.ProfileName))
		return res, nil
	}

	userHome := filepath.Join(opts.PrefixDir, "drive_c/users", opts.WineUser)
	ownRoot := filepath.Join(cfh.ProfileDir(opts.PrefixName), opts.WineUser)

	for _, name := range dirs {
		target := filepath.Join(cfh.SharedProfileDir(opts.ProfileName), name)
		linkPath := filepath.Join(userHome, name)

		// The prefix's own extraction is the specific case and the persona is the
		// general one; letting both exist is two sources of truth for one path.
		if _, err := os.Lstat(filepath.Join(ownRoot, name)); err == nil {
			res.Conflict = append(res.Conflict, fmt.Sprintf(
				"%s is externalized for this prefix (%s) and also presented by profile %q (%s)",
				name, filepath.Join(ownRoot, name), opts.ProfileName, target))
			continue
		}

		info, lstatErr := os.Lstat(linkPath)
		if lstatErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				if cur, readErr := os.Readlink(linkPath); readErr == nil && cur == target {
					res.Linked = append(res.Linked, name)
					continue
				}
			} else if info.IsDir() {
				empty, emptyErr := internal.DirIsEmpty(linkPath)
				if emptyErr != nil || !empty {
					// State written outside a session. Same call as LinkProfile: say
					// so and leave it, because deleting it is the loss this prevents.
					res.Warned = append(res.Warned, fmt.Sprintf("%s is not empty and not linked; leaving it", linkPath))
					continue
				}
			}
		}

		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "+ symlink %s -> %s\n", linkPath, target)
			res.Linked = append(res.Linked, name)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
			return res, err
		}
		if lstatErr == nil {
			if err := os.RemoveAll(linkPath); err != nil {
				return res, err
			}
		}
		if err := os.Symlink(target, linkPath); err != nil {
			return res, err
		}
		res.Linked = append(res.Linked, name)
	}
	return res, nil
}

// MoveProfileDirs moves a prefix's extracted profile into a shared persona, so an
// existing prefix can join one without copying anything by hand.
func MoveProfileDirs(cfh internal.CellarFH, prefixName, wineUser, profileName string, dryRun bool) ([]string, error) {
	own := filepath.Join(cfh.ProfileDir(prefixName), wineUser)
	entries, err := os.ReadDir(own)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	root := cfh.SharedProfileDir(profileName)

	var moved []string
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		src := filepath.Join(own, e.Name())
		dst := filepath.Join(root, e.Name())
		if _, err := os.Lstat(dst); err == nil {
			// Two sources of truth again, in the other direction: refuse rather than
			// merge two directories that mean the same thing.
			return moved, fmt.Errorf("profile %q already presents %q; resolve %s first",
				profileName, e.Name(), dst)
		}
		if dryRun {
			fmt.Fprintf(os.Stderr, "+ move %s -> %s (shared)\n", src, dst)
			moved = append(moved, e.Name())
			continue
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			return moved, err
		}
		if err := moveDirMerge(src, dst); err != nil {
			return moved, err
		}
		// The prefix keeps its now-empty directory; compose replaces it with a link.
		if err := os.MkdirAll(src, 0o755); err != nil {
			return moved, err
		}
		moved = append(moved, e.Name())
	}
	return moved, nil
}

// profileNameValid reports a persona name usable as one path component.
func profileNameValid(name string) bool {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return false
	}
	return true
}

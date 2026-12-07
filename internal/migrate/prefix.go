package migrate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"Cellar/internal"
)

// Prefix relocates an existing Wine prefix into cfh.Prefixes/<name>,
// rewrites prefix-internal symlinks, repairs dangling app symlinks,
// and optionally replaces the source path with a symlink.
func Prefix(cfh internal.CellarFH, src, name, mode string, dryRun bool) error {
	if mode == "" {
		mode = "link"
	}
	switch mode {
	case "link", "keep", "delete":
	default:
		return fmt.Errorf("invalid migrate mode %q (want link, keep, or delete)", mode)
	}

	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return fmt.Errorf("invalid destination name: %q", name)
	}

	srcAbs, err := internal.ResolveCanonical(src)
	if err != nil {
		return fmt.Errorf("resolve source %s: %w", src, err)
	}
	destAbs, err := internal.ResolveCanonical(filepath.Join(cfh.Prefixes, name))
	if err != nil {
		return fmt.Errorf("resolve destination: %w", err)
	}

	if !internal.IsWinePrefix(srcAbs) {
		return fmt.Errorf("not a Wine prefix: %s", srcAbs)
	}
	if srcAbs == destAbs {
		return fmt.Errorf("source and destination are identical: %s", srcAbs)
	}

	if err := internal.EnsureEmptyOrAbsent(destAbs); err != nil {
		return err
	}

	// fail with a clear message rather than a bare exec error
	if err := internal.RequireCmd("rsync"); err != nil {
		return err
	}

	if dryRun {
		fmt.Fprintf(os.Stderr, "+ mkdir -p %s\n", destAbs)
		fmt.Fprintf(os.Stderr, "+ rsync -aHAX --numeric-ids %s/ %s/\n", srcAbs, destAbs)
	} else {
		if err := os.MkdirAll(destAbs, 0o755); err != nil {
			return fmt.Errorf("create destination %s: %w", destAbs, err)
		}
		cmd := exec.Command("rsync", "-aHAX", "--numeric-ids", "--info=progress2", srcAbs+"/", destAbs+"/")
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("rsync failed: %w", err)
		}
	}

	if err := fixDosdevices(srcAbs, destAbs, dryRun); err != nil {
		return err
	}
	if err := fixAppLinks(cfh, destAbs, dryRun); err != nil {
		return err
	}

	if !dryRun {
		if !internal.IsWinePrefix(destAbs) {
			return fmt.Errorf("post-copy check failed: %s is not a valid prefix", destAbs)
		}
		srcSize := internal.DirApparentSize(srcAbs)
		destSize := internal.DirApparentSize(destAbs)
		if srcSize != destSize {
			fmt.Fprintf(os.Stderr, "migrate: WARN apparent-size mismatch (src=%d dst=%d)\n", srcSize, destSize)
		}
	}

	switch mode {
	case "keep":
	case "delete":
		if dryRun {
			fmt.Fprintf(os.Stderr, "+ rm -rf %s\n", srcAbs)
		} else if err := os.RemoveAll(srcAbs); err != nil {
			return fmt.Errorf("remove source %s: %w", srcAbs, err)
		}
	case "link":
		if dryRun {
			fmt.Fprintf(os.Stderr, "+ rm -rf %s && ln -s %s %s\n", srcAbs, destAbs, srcAbs)
		} else {
			if err := os.RemoveAll(srcAbs); err != nil {
				return fmt.Errorf("remove source before linking %s: %w", srcAbs, err)
			}
			if err := os.Symlink(destAbs, srcAbs); err != nil {
				return fmt.Errorf("symlink %s -> %s: %w", srcAbs, destAbs, err)
			}
		}
	}

	return nil
}

func fixDosdevices(src, dest string, dryRun bool) error {
	dosDir := filepath.Join(dest, "dosdevices")
	entries, err := os.ReadDir(dosDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}

	srcDriveC := filepath.Join(src, "drive_c")
	destDriveC := filepath.Join(dest, "drive_c")

	for _, e := range entries {
		linkPath := filepath.Join(dosDir, e.Name())
		info, err := os.Lstat(linkPath)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}

		tgt, err := os.Readlink(linkPath)
		if err != nil {
			continue
		}
		cleanTgt := filepath.Clean(tgt)

		var newTgt string
		if cleanTgt == srcDriveC || cleanTgt == destDriveC {
			newTgt = "../drive_c"
		} else if rel, ok := internal.SubPath(src, cleanTgt); ok {
			newTgt = filepath.Join(dest, rel)
		} else {
			continue
		}

		if dryRun {
			fmt.Fprintf(os.Stderr, "+ ln -sfn %s %s\n", newTgt, linkPath)
			continue
		}
		if err := internal.ReplaceSymlink(newTgt, linkPath); err != nil {
			return fmt.Errorf("relink %s: %w", linkPath, err)
		}
	}
	return nil
}

func fixAppLinks(cfh internal.CellarFH, dest string, dryRun bool) error {
	scanDirs := []string{
		filepath.Join(dest, "drive_c"),
		filepath.Join(dest, "drive_c/Program Files"),
	}

	for _, dir := range scanDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			linkPath := filepath.Join(dir, e.Name())
			info, err := os.Lstat(linkPath)
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				continue
			}

			if _, err := os.Stat(linkPath); err == nil {
				continue
			}

			appTarget := filepath.Join(cfh.Applications, e.Name())
			if st, err := os.Stat(appTarget); err == nil && st.IsDir() {
				if dryRun {
					fmt.Fprintf(os.Stderr, "+ ln -sfn %s %s\n", appTarget, linkPath)
					continue
				}
				if err := internal.ReplaceSymlink(appTarget, linkPath); err != nil {
					return fmt.Errorf("repoint dangling app link %s: %w", linkPath, err)
				}
			} else if raw, err := os.Readlink(linkPath); err == nil {
				fmt.Fprintf(os.Stderr, "migrate: WARN dangling symlink left as-is: %s -> %s\n", linkPath, raw)
			}
		}
	}
	return nil
}

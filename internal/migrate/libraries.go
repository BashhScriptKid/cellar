package migrate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"Cellar/internal"
)

// knownDXVKDLLs and knownVKD3DDLLs identify drop-in translation layer DLLs
// that should be declared via manifest runtime fields rather than hoarded
// as per-prefix loose copies.
var knownDXVKDLLs = map[string]struct{}{
	"d3d8.dll":      {},
	"d3d9.dll":      {},
	"d3d10core.dll": {},
	"d3d11.dll":     {},
	"dxgi.dll":      {},
}

var knownVKD3DDLLs = map[string]struct{}{
	"d3d12.dll":     {},
	"d3d12core.dll": {},
}

type LibrariesOptions struct {
	PrefixName string
	PrefixDir  string
	RunnerDir  string // path to Wine runner root (e.g. /Windows/System/Wine/11.18-staging-wow64)
	DryRun     bool
}

type MigratedLibrary struct {
	Arch      string // "system32" or "syswow64"
	Name      string
	TargetDir string
}

type LibrariesResult struct {
	Moved          []MigratedLibrary
	DetectedDXVK   bool
	DetectedVKD3D  bool
	SkippedBuiltin int
}

// Libraries extracts non-Wine native DLLs/OCXs from drive_c/windows/{system32,syswow64}
// into Support/Prefixes/Libraries/<prefix>/{system32,syswow64}/ and symlinks them
// back so custom native overrides survive compose --rebuild.
func Libraries(cfh internal.CellarFH, opts LibrariesOptions) (LibrariesResult, error) {
	var res LibrariesResult

	if opts.PrefixName == "" {
		opts.PrefixName = filepath.Base(opts.PrefixDir)
	}

	runnerBuiltins := collectRunnerDLLs(opts.RunnerDir)
	libRoot := cfh.LibrariesDir(opts.PrefixName)

	for _, arch := range []string{"system32", "syswow64"} {
		winDir := filepath.Join(opts.PrefixDir, "drive_c", "windows", arch)
		entries, err := os.ReadDir(winDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return res, fmt.Errorf("read %s: %w", winDir, err)
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			lower := strings.ToLower(name)
			if !strings.HasSuffix(lower, ".dll") && !strings.HasSuffix(lower, ".ocx") {
				continue
			}

			src := filepath.Join(winDir, name)
			info, err := os.Lstat(src)
			if err != nil {
				return res, err
			}

			// Symlinks are already externalized or managed by compose.
			if info.Mode()&os.ModeSymlink != 0 {
				continue
			}

			// Check if this is an unmodified Wine placeholder/builtin PE.
			if isWineBuiltinPE(src) {
				res.SkippedBuiltin++
				continue
			}

			// If Wine ships a DLL with this name and the file in drive_c isn't a
			// native replacement (still a Wine builtin), skip it.
			if _, inRunner := runnerBuiltins[lower]; inRunner && isWineSignedOrStub(src) {
				res.SkippedBuiltin++
				continue
			}

			// Flag DXVK/VKD3D drop-ins so the caller can promote them to manifest
			// runtime settings instead of duplicating runtime binaries per prefix.
			if _, isDXVK := knownDXVKDLLs[lower]; isDXVK && hasMarkerString(src, "dxvk") {
				res.DetectedDXVK = true
				continue
			}
			if _, isVKD3D := knownVKD3DDLLs[lower]; isVKD3D && hasMarkerString(src, "vkd3d") {
				res.DetectedVKD3D = true
				continue
			}

			dstDir := filepath.Join(libRoot, arch)
			dst := filepath.Join(dstDir, name)

			if opts.DryRun {
				fmt.Fprintf(os.Stderr, "+ move %s -> %s (symlink)\n", src, dst)
				res.Moved = append(res.Moved, MigratedLibrary{
					Arch:      arch,
					Name:      name,
					TargetDir: dstDir,
				})
				continue
			}

			if err := os.MkdirAll(dstDir, 0o755); err != nil {
				return res, err
			}

			if err := moveFile(src, dst, info.Mode().Perm()); err != nil {
				return res, fmt.Errorf("externalize %s/%s: %w", arch, name, err)
			}

			if err := os.Symlink(dst, src); err != nil {
				return res, fmt.Errorf("symlink %s -> %s: %w", src, dst, err)
			}

			res.Moved = append(res.Moved, MigratedLibrary{
				Arch:      arch,
				Name:      name,
				TargetDir: dstDir,
			})
		}
	}

	sort.Slice(res.Moved, func(i, j int) bool {
		if res.Moved[i].Arch != res.Moved[j].Arch {
			return res.Moved[i].Arch < res.Moved[j].Arch
		}
		return res.Moved[i].Name < res.Moved[j].Name
	})

	return res, nil
}

// LinkLibraries re-attaches externalized DLLs from Support/Prefixes/Libraries/<prefix>/
// into drive_c/windows/{system32,syswow64}/ during compose or compose --rebuild.
func LinkLibraries(cfh internal.CellarFH, prefixName, prefixDir string, dryRun bool) error {
	libRoot := cfh.LibrariesDir(prefixName)

	for _, arch := range []string{"system32", "syswow64"} {
		srcDir := filepath.Join(libRoot, arch)
		entries, err := os.ReadDir(srcDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}

		winDir := filepath.Join(prefixDir, "drive_c", "windows", arch)
		if !dryRun {
			if err := os.MkdirAll(winDir, 0o755); err != nil {
				return err
			}
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			target := filepath.Join(srcDir, entry.Name())
			linkPath := filepath.Join(winDir, entry.Name())

			if _, err := os.Lstat(linkPath); err == nil {
				if dryRun {
					fmt.Fprintf(os.Stderr, "+ replace %s -> %s\n", linkPath, target)
					continue
				}
				// Remove any Wine placeholder stub so the native symlink wins.
				if err := os.Remove(linkPath); err != nil {
					return err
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

func collectRunnerDLLs(runnerDir string) map[string]struct{} {
	builtins := make(map[string]struct{})
	if runnerDir == "" {
		return builtins
	}

	subDirs := []string{
		filepath.Join(runnerDir, "lib", "wine", "x86_64-windows"),
		filepath.Join(runnerDir, "lib", "wine", "i386-windows"),
		filepath.Join(runnerDir, "lib64", "wine", "x86_64-windows"),
	}

	for _, dir := range subDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			lower := strings.ToLower(e.Name())
			if strings.HasSuffix(lower, ".dll") || strings.HasSuffix(lower, ".ocx") {
				builtins[lower] = struct{}{}
			}
		}
	}
	return builtins
}

// isWineBuiltinPE detects Wine's fake PE placeholder stubs written into
// drive_c/windows/{system32,syswow64} by wineboot.
func isWineBuiltinPE(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	header := buf[:n]

	return bytes.Contains(header, []byte("Wine placeholder DLL")) ||
		bytes.Contains(header, []byte("Wine builtin DLL"))
}

func isWineSignedOrStub(path string) bool {
	return isWineBuiltinPE(path)
}

func hasMarkerString(path, token string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return bytes.Contains(bytes.ToLower(data), []byte(strings.ToLower(token)))
}

func moveFile(src, dst string, perm os.FileMode) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !isCrossDevice(err) {
		return err
	}
	if err := copyFilePreserve(src, dst, perm); err != nil {
		return err
	}
	return os.Remove(src)
}

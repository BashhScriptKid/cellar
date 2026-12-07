package migrate

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"Cellar/internal"
	"github.com/BurntSushi/toml"
)

type ImportOptions struct {
	SourcePrefix string
	Name         string
	Mode         string // "link" (default), "keep", "delete"
	DryRun       bool
	Force        bool
	Runner       string
	Launcher     string
	Arch         string
}

// Create a prefix manifest, relocating the prefix if needed.
//
// Combines `migrate` with manifest generation: inspects an existing Wine
// prefix for its arch, apps, injected components and AppData links, then
// writes /Windows/Prefixes/.manifests/<name>.toml.
//

func Import(cfh internal.CellarFH, opts ImportOptions) error {
	if opts.Mode == "" {
		opts.Mode = "link"
	}

	// 1. Validate & resolve source
	srcReal, err := filepath.EvalSymlinks(opts.SourcePrefix)
	if err != nil {
		return fmt.Errorf("resolve source %s: %w", opts.SourcePrefix, err)
	}
	if !internal.IsWinePrefix(srcReal) {
		return fmt.Errorf("not a Wine prefix: %s", srcReal)
	}

	var derived string
	var needMove bool

	if rel, ok := internal.SubPath(cfh.Prefixes, srcReal); ok {
		if strings.Contains(rel, "/") {
			return fmt.Errorf("prefix is nested under %s: %s", cfh.Prefixes, srcReal)
		}
		derived = rel
	} else {
		derived = internal.InvalidChars.ReplaceAllString(filepath.Base(srcReal), "_")
		if derived == "" {
			derived = "prefix"
		}
		needMove = true
	}

	name := opts.Name
	if name == "" {
		name = derived
	}
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return fmt.Errorf("invalid prefix name: %q", name)
	}
	if !needMove && name != derived {
		if opts.Mode == "keep" {
			needMove = true
		} else {
			return fmt.Errorf("prefix is already at %s; name must stay %q (or use --keep)", srcReal, derived)
		}
	}

	dest := filepath.Join(cfh.Prefixes, name)
	conf := filepath.Join(cfh.Manifests, name+".toml")

	if _, err := os.Stat(conf); err == nil && !opts.Force && !opts.DryRun {
		return fmt.Errorf("manifest already exists: %s (use --force to overwrite)", conf)
	}

	// 2. Relocate if needed (stub until migrate.go is ported)
	if needMove {
		if err := Prefix(cfh, srcReal, name, opts.Mode, opts.DryRun); err != nil {
			return err
		}
	}
	if !opts.DryRun && !internal.IsWinePrefix(dest) {
		return fmt.Errorf("post-move check failed: %s", dest)
	}

	inspectDir := dest
	if opts.DryRun && needMove {
		inspectDir = srcReal
	}

	// 3. Inspect prefix & build manifest
	m, err := inspectPrefix(cfh, inspectDir, name, opts)
	if err != nil {
		return err
	}

	// 4. Output or save
	if opts.DryRun {
		var buf bytes.Buffer
		if err := toml.NewEncoder(&buf).Encode(m); err != nil {
			return err
		}
		fmt.Printf("----- %s -----\n%s----- end -----\n", conf, buf.String())
		return nil
	}

	return m.Save(conf)
}

func inspectPrefix(cfh internal.CellarFH, dir, name string, opts ImportOptions) (internal.Manifest, error) {
	arch := opts.Arch
	if arch == "" {
		arch = internal.DetectWineArch(dir)
	}
	if arch != "win32" && arch != "win64" {
		return internal.Manifest{}, fmt.Errorf("invalid arch: %s (want win32 or win64)", arch)
	}

	runner := opts.Runner
	if runner == "" {
		runner = internal.GetDefaultWineRuntime(cfh.System)
	}

	// The pool's own home, as NewManifest uses. Binding the host home here gave
	// an imported prefix a different HOME from a scaffolded one, which no
	// manifest in the pool would have shown.
	home := cfh.User

	m := internal.Manifest{
		Prefix:    name,
		Runner:    runner,
		Arch:      arch,
		Launcher:  opts.Launcher,
		DXVK:      internal.DetectDLLComponent(cfh, dir, "DXVK", "d3d11.dll"),
		VKD3D:     internal.DetectDLLComponent(cfh, dir, "VKD3D", "d3d12.dll"),
		VCXX:      internal.DetectDLLComponent(cfh, dir, "Visual CXX", "msvcp140.dll"),
		Fonts:     internal.DetectFonts(cfh, dir),
		HomeBind:  home,
		AppDrive:  "d",
		UnixDrive: "x",
		Bridges: map[string]string{
			"media": "/media",
			"mnt":   "/mnt",
		},
		Apps:    internal.DetectApps(cfh, dir),
		AppData: internal.DetectAppData(cfh, dir),
	}
	return m, nil
}

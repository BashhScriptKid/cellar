package migrate

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"Cellar/internal"
)

type AppDataOptions struct {
	PrefixArg  string
	Apply      bool // false = dry-run (default)
	All        bool
	List       bool
	NoManifest bool
	Namespace  string
	WineUser   string
	Only       []string
	Exclude    []string
	Scopes     []string // "local", "local-low", "roaming", "program-data"
}

var validNamespaceRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var defaultAppDataExcludes = []string{
	"microsoft*", "microsoftedge", "temp", "wine_gecko", "wine-mono",
	"package cache", "d3dscache", "crashdumps", "nvidia", "amd", "intel",
	"packages", "virtualstore", "connecteddevicesplatform", "comms",
	"elevateddiagnostics", "history", "iconcache", "placeholdertilelogofolder",
	"programs", "osu!", "{*}",
}

type appDataCandidate struct {
	Scope    string
	App      string
	Src      string
	Bucket   string
	Status   string // "move", "empty-target", "already", "conflict", "foreign-link", "dangling", "not-dir"
	Target   string
	Excluded bool
}

// AppData externalizes AppData/Local, AppData/Roaming, and drive_c/ProgramData
// directories into cfh.SupportApplications, replaces them with symlinks, and updates the manifest.
func AppData(cfh internal.CellarFH, opts AppDataOptions) error {
	if opts.Apply && !opts.All && !opts.List && len(opts.Only) == 0 {
		return fmt.Errorf("--apply needs --all or --only")
	}

	prefix, err := resolvePrefixArg(cfh, opts.PrefixArg)
	if err != nil {
		return err
	}
	if !internal.IsWinePrefix(prefix) {
		return fmt.Errorf("not a Wine prefix: %s", prefix)
	}
	if rel, ok := internal.SubPath(cfh.Prefixes, prefix); ok && strings.Contains(rel, "/") {
		return fmt.Errorf("prefix is nested under %s: %s", cfh.Prefixes, prefix)
	}

	name := filepath.Base(prefix)
	var manifestPath string
	var manifest internal.Manifest

	if !opts.NoManifest {
		if _, ok := internal.SubPath(cfh.Prefixes, prefix); !ok {
			return fmt.Errorf("prefix is outside %s; pass --no-manifest", cfh.Prefixes)
		}
		manifestPath, err = internal.ResolveManifestPath(cfh, name)
		if err != nil {
			return fmt.Errorf("no manifest for %s (run import, or pass --no-manifest): %w", name, err)
		}
		manifest, err = internal.LoadManifest(manifestPath)
		if err != nil {
			return err
		}
	}

	if opts.Namespace != "" {
		if opts.Namespace == "." || opts.Namespace == ".." || !validNamespaceRe.MatchString(opts.Namespace) {
			return fmt.Errorf("invalid --namespace: %q", opts.Namespace)
		}
	}
	if opts.WineUser != "" {
		if opts.WineUser == "." || opts.WineUser == ".." || strings.Contains(opts.WineUser, "/") {
			return fmt.Errorf("invalid --user: %q", opts.WineUser)
		}
	}

	scopes, err := normalizeScopes(opts.Scopes)
	if err != nil {
		return err
	}

	wineUser, userDir, err := resolvePrefixUser(prefix, opts.WineUser, manifest.WineUser)
	if err != nil {
		return err
	}

	candidates := scanAppDataCandidates(cfh, prefix, userDir, scopes, opts)
	if len(candidates) == 0 {
		fmt.Fprintf(os.Stderr, "migrate-appdata: no candidates under %s\n", prefix)
		return nil
	}

	selected := selectCandidates(candidates, opts)
	showAll := opts.List || (!opts.All && len(opts.Only) == 0)

	modeLabel := "dry-run"
	if opts.Apply {
		modeLabel = "apply"
	}
	nsLabel := opts.Namespace
	if nsLabel == "" {
		nsLabel = "<none>"
	}
	fmt.Fprintf(os.Stderr, "migrate-appdata: prefix=%s user=%s namespace=%s mode=%s\n", prefix, wineUser, nsLabel, modeLabel)

	fmt.Printf("  %-12s %-34s %-13s %s\n", "SCOPE", "APP", "STATUS", "TARGET")
	for i, c := range candidates {
		if !showAll && !selected[i] {
			continue
		}
		status := c.Status
		if showAll && c.Excluded && !selected[i] {
			status = "excluded"
		}
		fmt.Printf("  %-12s %-34s %-13s %s\n", c.Scope, c.App, status, c.Target)
	}

	if opts.List {
		return nil
	}
	if showAll {
		fmt.Fprintln(os.Stderr, "migrate-appdata: no selection; use --all or --only (with --apply) to migrate")
		return nil
	}
	if len(selected) == 0 {
		fmt.Fprintln(os.Stderr, "migrate-appdata: WARN nothing selected")
		return nil
	}

	var moved, already, skipped, conflicts int
	var migrated []appDataCandidate

	for i, c := range candidates {
		if !selected[i] {
			continue
		}
		tgtAbs := filepath.Join(cfh.SupportApplications, c.Target)

		switch c.Status {
		case "move":
			fmt.Fprintf(os.Stderr, "migrate-appdata: move %s/%s -> %s\n", c.Scope, c.App, c.Target)
			if err := moveAndLinkAppData(c.Src, tgtAbs, !opts.Apply); err != nil {
				return err
			}
			migrated = append(migrated, c)
			moved++

		case "empty-target":
			fmt.Fprintf(os.Stderr, "migrate-appdata: replace empty target for %s/%s -> %s\n", c.Scope, c.App, c.Target)
			if !opts.Apply {
				fmt.Fprintf(os.Stderr, "+ rmdir %s\n", tgtAbs)
			} else if err := os.Remove(tgtAbs); err != nil {
				return fmt.Errorf("remove empty target %s: %w", tgtAbs, err)
			}
			if err := moveAndLinkAppData(c.Src, tgtAbs, !opts.Apply); err != nil {
				return err
			}
			migrated = append(migrated, c)
			moved++

		case "already":
			fmt.Fprintf(os.Stderr, "migrate-appdata: already externalised: %s/%s -> %s\n", c.Scope, c.App, c.Target)
			migrated = append(migrated, c)
			already++

		case "conflict":
			fmt.Fprintf(os.Stderr, "migrate-appdata: WARN conflict: %s exists and is not empty (try --namespace)\n", tgtAbs)
			conflicts++

		case "foreign-link":
			fmt.Fprintf(os.Stderr, "migrate-appdata: WARN skipped: %s/%s links outside %s -> %s\n", c.Scope, c.App, cfh.SupportApplications, c.Target)
			skipped++

		case "dangling":
			fmt.Fprintf(os.Stderr, "migrate-appdata: WARN skipped: %s/%s is a dangling symlink\n", c.Scope, c.App)
			skipped++

		default:
			fmt.Fprintf(os.Stderr, "migrate-appdata: WARN skipped: %s/%s (status=%s)\n", c.Scope, c.App, c.Status)
			skipped++
		}
	}

	if !opts.NoManifest && len(migrated) > 0 {
		if mergeManifestAppData(&manifest, migrated) {
			if !opts.Apply {
				fmt.Fprintf(os.Stderr, "migrate-appdata: manifest would be updated: %s\n", manifestPath)
			} else {
				if err := manifest.Save(manifestPath); err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "migrate-appdata: updated manifest: %s\n", manifestPath)
			}
		} else {
			fmt.Fprintln(os.Stderr, "migrate-appdata: manifest unchanged")
		}
	}

	if !opts.Apply {
		fmt.Fprintf(os.Stderr, "migrate-appdata: summary (dry run): move=%d already=%d skip=%d conflict=%d\n", moved, already, skipped, conflicts)
		fmt.Fprintln(os.Stderr, "migrate-appdata: pass --apply --all (or --only ...) to make changes")
	} else {
		fmt.Fprintf(os.Stderr, "migrate-appdata: summary: moved=%d already=%d skipped=%d conflicts=%d\n", moved, already, skipped, conflicts)
	}

	if conflicts > 0 {
		return fmt.Errorf("%d target conflict(s) encountered", conflicts)
	}
	return nil
}

func resolvePrefixArg(cfh internal.CellarFH, arg string) (string, error) {
	if strings.Contains(arg, "/") {
		return internal.ResolveCanonical(arg)
	}
	return filepath.Join(cfh.Prefixes, arg), nil
}

func normalizeScopes(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{"local", "local-low", "roaming", "program-data"}, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range raw {
		switch s {
		case "local", "local-low", "roaming", "program-data":
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		default:
			return nil, fmt.Errorf("invalid scope %q (want local, local-low, roaming, or program-data)", s)
		}
	}
	return out, nil
}

func resolvePrefixUser(prefix, optUser, manifestUser string) (string, string, error) {
	candidate := optUser
	if candidate == "" {
		candidate = manifestUser
	}
	if candidate == "" {
		if u, err := user.Current(); err == nil && u.Username != "" {
			candidate = u.Username
		} else {
			candidate = os.Getenv("USER")
		}
	}

	if candidate != "" {
		uDir := filepath.Join(prefix, "drive_c/users", candidate)
		if st, err := os.Stat(uDir); err == nil && st.IsDir() {
			return candidate, uDir, nil
		}
		if optUser != "" {
			return "", "", fmt.Errorf("user directory not found: %s", uDir)
		}
	}

	entries, _ := os.ReadDir(filepath.Join(prefix, "drive_c/users"))
	var found []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		switch e.Name() {
		case "Public", "All Users", "Default", "defaultuser0":
			continue
		}
		found = append(found, e.Name())
	}
	slices.Sort(found)

	if len(found) == 1 {
		return found[0], filepath.Join(prefix, "drive_c/users", found[0]), nil
	}
	if len(found) == 0 {
		return "", "", fmt.Errorf("no user dir found under drive_c/users; specify --user")
	}
	return "", "", fmt.Errorf("multiple user dirs found (%s); specify --user", strings.Join(found, ", "))
}

func scanAppDataCandidates(cfh internal.CellarFH, prefix, userDir string, scopes []string, opts AppDataOptions) []appDataCandidate {
	var out []appDataCandidate

	for _, scope := range scopes {
		var dir, bucket string
		switch scope {
		case "local":
			dir = filepath.Join(userDir, "AppData/Local")
			bucket = "Internal"
		case "local-low":
			dir = filepath.Join(userDir, "AppData/LocalLow")
			bucket = "Protected"
		case "roaming":
			dir = filepath.Join(userDir, "AppData/Roaming")
			bucket = "Private"
		case "program-data":
			dir = filepath.Join(prefix, "drive_c/ProgramData")
			bucket = "Public"
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "migrate-appdata: WARN missing: %s\n", dir)
			continue
		}

		for _, e := range entries {
			app := e.Name()
			if strings.ContainsAny(app, "|\n\t") {
				fmt.Fprintf(os.Stderr, "migrate-appdata: WARN skipping unsafe name: %q\n", app)
				continue
			}

			src := filepath.Join(dir, app)
			info, err := os.Lstat(src)
			if err != nil {
				continue
			}
			isLink := info.Mode()&os.ModeSymlink != 0
			if !isLink && !info.IsDir() {
				continue
			}

			excluded := matchesAnyPattern(app, opts.Exclude)
			if len(opts.Only) == 0 && !excluded {
				excluded = matchesAnyPattern(app, defaultAppDataExcludes)
			}

			status, target := classifyAppDataEntry(cfh, src, bucket, opts.Namespace, app, isLink)
			out = append(out, appDataCandidate{
				Scope:    scope,
				App:      app,
				Src:      src,
				Bucket:   bucket,
				Status:   status,
				Target:   target,
				Excluded: excluded,
			})
		}
	}

	return out
}

func classifyAppDataEntry(cfh internal.CellarFH, src, bucket, namespace, app string, isLink bool) (string, string) {
	if isLink {
		resolved, err := filepath.EvalSymlinks(src)
		if err != nil {
			return "dangling", ""
		}
		if rel, ok := internal.SubPath(cfh.SupportApplications, resolved); ok {
			return "already", rel
		}
		return "foreign-link", resolved
	}

	var target string
	if namespace != "" {
		target = filepath.ToSlash(filepath.Join(bucket, namespace, app))
	} else {
		target = filepath.ToSlash(filepath.Join(bucket, app))
	}

	tgtAbs := filepath.Join(cfh.SupportApplications, target)
	info, err := os.Lstat(tgtAbs)
	if os.IsNotExist(err) {
		return "move", target
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "conflict", target
	}

	entries, err := os.ReadDir(tgtAbs)
	if err == nil && len(entries) == 0 {
		return "empty-target", target
	}
	return "conflict", target
}

func selectCandidates(candidates []appDataCandidate, opts AppDataOptions) map[int]bool {
	selected := map[int]bool{}

	if len(opts.Only) > 0 {
		onlySet := map[string]bool{}
		for _, item := range opts.Only {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				onlySet[trimmed] = true
			}
		}
		foundApps := map[string]bool{}
		for i, c := range candidates {
			if onlySet[c.App] {
				foundApps[c.App] = true
				if matchesAnyPattern(c.App, opts.Exclude) {
					fmt.Fprintf(os.Stderr, "migrate-appdata: WARN excluded by --exclude: %s\n", c.App)
				} else {
					selected[i] = true
				}
			}
		}
		for app := range onlySet {
			if !foundApps[app] {
				fmt.Fprintf(os.Stderr, "migrate-appdata: WARN not found in selected scopes: %s\n", app)
			}
		}
		return selected
	}

	if opts.All {
		for i, c := range candidates {
			if !c.Excluded {
				selected[i] = true
			}
		}
	}
	return selected
}

func matchesAnyPattern(name string, patterns []string) bool {
	lower := strings.ToLower(name)
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if matched, err := filepath.Match(pat, lower); err == nil && matched {
			return true
		}
	}
	return false
}

func moveAndLinkAppData(src, tgt string, dryRun bool) error {
	parent := filepath.Dir(tgt)
	if dryRun {
		fmt.Fprintf(os.Stderr, "+ mkdir -p %s\n", parent)
		fmt.Fprintf(os.Stderr, "+ mv %s %s\n", src, tgt)
		fmt.Fprintf(os.Stderr, "+ ln -sfn %s %s\n", tgt, src)
		return nil
	}

	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create support dir %s: %w", parent, err)
	}

	if err := os.Rename(src, tgt); err != nil {
		if !errors.Is(err, syscall.EXDEV) {
			return fmt.Errorf("move %s -> %s: %w", src, tgt, err)
		}
		if err := copyDirTree(src, tgt); err != nil {
			return fmt.Errorf("cross-device copy %s -> %s: %w", src, tgt, err)
		}
		if err := os.RemoveAll(src); err != nil {
			return fmt.Errorf("cleanup %s after copy: %w", src, err)
		}
	}

	if err := os.Symlink(tgt, src); err != nil {
		return fmt.Errorf("symlink %s -> %s: %w", src, tgt, err)
	}

	resolvedSrc, err1 := filepath.EvalSymlinks(src)
	resolvedTgt, err2 := filepath.EvalSymlinks(tgt)
	if err1 != nil || err2 != nil || resolvedSrc != resolvedTgt {
		return fmt.Errorf("post-move symlink verification failed: %s -> %s", src, tgt)
	}
	return nil
}

func copyDirTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}

		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()

		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

func mergeManifestAppData(m *internal.Manifest, migrated []appDataCandidate) bool {
	indexByApp := make(map[string]int, len(m.AppData))
	for i, entry := range m.AppData {
		indexByApp[entry.App] = i
	}

	changed := false
	for _, c := range migrated {
		idx, exists := indexByApp[c.App]
		if !exists {
			m.AppData = append(m.AppData, internal.ManifestAppData{App: c.App})
			idx = len(m.AppData) - 1
			indexByApp[c.App] = idx
			changed = true
		}

		entry := &m.AppData[idx]
		switch c.Scope {
		case "local":
			if entry.Local != c.Target {
				entry.Local = c.Target
				changed = true
			}
		case "roaming":
			if entry.Roaming != c.Target {
				entry.Roaming = c.Target
				changed = true
			}
		case "program-data":
			if entry.ProgramData != c.Target {
				entry.ProgramData = c.Target
				changed = true
			}
		}
	}
	return changed
}

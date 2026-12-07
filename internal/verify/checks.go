package verify

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func verifyWinetricksRecipe(
	componentName, relPath, componentDir, rawVerbs string,
	pWarn func(string, ...any),
) {
	verbCount := 0
	for _, line := range strings.Split(rawVerbs, "\n") {
		verb := strings.TrimSpace(line)
		if verb == "" || strings.HasPrefix(verb, "#") {
			continue
		}
		verbCount++

		verbCacheDir := filepath.Join(componentDir, verb)
		if !dirHasFiles(verbCacheDir) {
			pWarn("%s: winetricks cache missing/empty for '%s': %s/%s", componentName, verb, relPath, verb)
		}
	}

	if verbCount == 0 {
		pWarn("%s: empty winetricks.verb: %s", componentName, relPath)
	}
}

func hasFileWithExt(dir, ext string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ext) {
			return true
		}
	}
	return false
}

func dirHasFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			return true
		}
	}
	return false
}

func hasMSIWithinDepth2(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		depth := strings.Count(rel, string(filepath.Separator))
		if d.IsDir() && depth >= 2 {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".msi") {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func hasFontFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext == ".ttf" || ext == ".otf" {
			return true
		}
	}
	return false
}

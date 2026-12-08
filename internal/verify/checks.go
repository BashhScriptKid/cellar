package verify

import (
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

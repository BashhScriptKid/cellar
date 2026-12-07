package internal

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// ComposeStamp records the compose that built a prefix. It is data in the pool's
// own format: it used to be key=value lines under the name .compose.lock, which
// was neither a lock nor TOML.
type ComposeStamp struct {
	Manifest       string    `toml:"manifest"`
	ManifestSHA256 string    `toml:"manifest_sha256"`
	Runner         string    `toml:"runner"`
	Arch           string    `toml:"arch"`
	Apps           []string  `toml:"apps,omitempty"`
	Composed       time.Time `toml:"composed"`
}

// ComposeStampPath is the current stamp location.
func ComposeStampPath(prefixDir string) string {
	return filepath.Join(prefixDir, ".compose.toml")
}

// LegacyComposeStampPath is where the shell prototype's stamp lived.
func LegacyComposeStampPath(prefixDir string) string {
	return filepath.Join(prefixDir, ".compose.lock")
}

// ReadComposeStamp reads a prefix's stamp, converting a legacy one on the fly.
func ReadComposeStamp(prefixDir string) (ComposeStamp, error) {
	var stamp ComposeStamp
	if _, err := os.Stat(ComposeStampPath(prefixDir)); err == nil {
		if _, err := toml.DecodeFile(ComposeStampPath(prefixDir), &stamp); err != nil {
			return stamp, err
		}
		return stamp, nil
	}

	// legacy: manifest=, runner=, arch=, apps=, and a bare RFC3339 timestamp
	data, err := os.ReadFile(LegacyComposeStampPath(prefixDir))
	if err != nil {
		return stamp, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(line, "manifest="):
			stamp.Manifest = strings.TrimPrefix(line, "manifest=")
		case strings.HasPrefix(line, "runner="):
			stamp.Runner = strings.TrimPrefix(line, "runner=")
		case strings.HasPrefix(line, "arch="):
			stamp.Arch = strings.TrimPrefix(line, "arch=")
		case strings.HasPrefix(line, "apps="):
			stamp.Apps = strings.Fields(strings.TrimPrefix(line, "apps="))
		default:
			if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(line)); err == nil {
				stamp.Composed = ts
			}
		}
	}
	return stamp, nil
}

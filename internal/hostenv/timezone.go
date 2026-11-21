// Package hostenv reads facts about the host that get carried into containers.
package hostenv

import (
	"os"
	"path/filepath"
	"strings"
)

// Timezone returns the host's IANA zone name (e.g. Europe/Berlin), or "" if it
// can't be determined. tzEnv is the host's $TZ, which wins unless it is a file
// path (that wouldn't resolve inside the container). Otherwise the zone comes
// from the localtime symlink in etcDir (Linux and macOS), then Debian's
// timezone file.
func Timezone(tzEnv, etcDir string) string {
	tz := strings.TrimPrefix(tzEnv, ":")
	if tz != "" && !strings.HasPrefix(tz, "/") {
		return tz
	}
	if link, err := os.Readlink(filepath.Join(etcDir, "localtime")); err == nil {
		const marker = "zoneinfo/"
		if i := strings.LastIndex(link, marker); i >= 0 {
			return link[i+len(marker):]
		}
	}
	if data, err := os.ReadFile(filepath.Join(etcDir, "timezone")); err == nil {
		line, _, _ := strings.Cut(string(data), "\n")
		return strings.TrimSpace(line)
	}
	return ""
}

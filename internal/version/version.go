// Package version provides build identification for forge across the CLI,
// HTTP/JSON API, Web UI, and TUI.
package version

import (
	"fmt"
	"runtime/debug"
	"strings"
)

// Release is the major.minor release line.
// Build is a monotonic counter incremented on each testable change so developers
// can verify immediately via `forge --version` (and the Web UI / `/api/health`)
// whether their compiled binary and running server have the latest code.
var (
	Release   = "0.2"
	Build     = "38"
	Commit    = ""
	BuildTime = ""
)

// Short returns the concise release+build tag (e.g. "0.1-b1").
func Short() string {
	r := strings.TrimSpace(Release)
	if r == "" {
		r = "0.1"
	}
	b := strings.TrimSpace(Build)
	if b == "" {
		return r
	}
	return fmt.Sprintf("%s-b%s", r, b)
}

// ResolvedCommit returns the ldflags commit if set, otherwise falls back to
// Go's embedded VCS build info (with "-dirty" when uncommitted changes exist).
func ResolvedCommit() string {
	if c := strings.TrimSpace(Commit); c != "" && c != "none" && c != "unknown" {
		return c
	}
	if rev, dirty, _ := readVCSInfo(); rev != "" {
		if len(rev) > 7 {
			rev = rev[:7]
		}
		if dirty {
			return rev + "-dirty"
		}
		return rev
	}
	return "unknown"
}

// ResolvedBuildTime returns the ldflags build timestamp if set, otherwise falls
// back to Go's embedded VCS commit time.
func ResolvedBuildTime() string {
	if t := strings.TrimSpace(BuildTime); t != "" && t != "unknown" {
		return t
	}
	if _, _, vcsTime := readVCSInfo(); vcsTime != "" {
		return vcsTime
	}
	return "unknown"
}

// Full returns the full human-readable version banner printed by `forge --version`.
func Full() string {
	return fmt.Sprintf("forge %s (commit=%s built=%s)", Short(), ResolvedCommit(), ResolvedBuildTime())
}

func readVCSInfo() (revision string, dirty bool, commitTime string) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false, ""
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		case "vcs.time":
			commitTime = s.Value
		}
	}
	return revision, dirty, commitTime
}

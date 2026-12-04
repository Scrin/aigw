// Package version is aigw's version and revision, set at build time with -ldflags.
package version

import "runtime/debug"

// Version and Revision are set by the build: -X github.com/Scrin/aigw/internal/version.Version=v0.1.0.
var (
	Version  = "dev"
	Revision = ""
)

// String is the version, with the revision when known: from the build flags, or else from the VCS information Go
// records in the binary.
func String() string {
	rev := Revision
	if rev == "" {
		rev = vcsRevision()
	}
	if rev == "" {
		return Version
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	return Version + " (" + rev + ")"
}

// FullRevision is the revision as recorded, unshortened, or "" when unknown.
func FullRevision() string {
	if Revision != "" {
		return Revision
	}
	return vcsRevision()
}

func vcsRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
}

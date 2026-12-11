// Package version holds build metadata, set with -ldflags at release time.
package version

// Build metadata. The defaults are for untagged local builds.
var (
	// Version is the release tag, such as v0.1.0.
	Version = "dev"
	// Commit is the short git commit hash.
	Commit = "none"
	// Date is the build time, in RFC 3339 format.
	Date = "unknown"
)

// String is the version line bonded version prints.
func String() string { return "bonded " + Version + " (" + Commit + ", " + Date + ")" }

package fs

import (
	"path"
	"strings"
)

// Clean returns name as a cleaned, rooted, slash-separated path. A leading "/"
// is added when missing, and any ".." that would climb above the root is
// collapsed by path.Clean, so a value returned by Clean can never reference
// anything outside the filesystem's namespace. This is the single choke point
// that gives every FS implementation path-traversal confinement.
func Clean(name string) string {
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	return path.Clean(name)
}

// Resolve interprets name relative to dir (both inside the FS namespace) and
// returns a cleaned, rooted path. Absolute names ignore dir.
func Resolve(dir, name string) string {
	if strings.HasPrefix(name, "/") {
		return Clean(name)
	}
	if dir == "" {
		dir = "/"
	}
	return Clean(path.Join(dir, name))
}

// Package setup decides and runs a service's setup steps: which files a
// step's inputs match, the step's fingerprint, and whether an unchanged
// fingerprint lets it be skipped.
package setup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

const nodeModules = "node_modules"

// Match returns the files under dir that any of patterns matches, as sorted,
// unique, slash-separated paths relative to dir. Walking never enters a
// hidden directory or node_modules unless the pattern names it literally, so
// "**" stays fast in a large checkout; symlinked directories are not
// followed, symlinked files are matched, and directories it may not read are
// skipped.
func Match(dir string, patterns []string) ([]string, error) {
	seen := map[string]bool{}
	for _, pattern := range patterns {
		if err := matchOne(dir, pattern, seen); err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}

func matchOne(dir, pattern string, seen map[string]bool) error {
	base, _ := doublestar.SplitPattern(pattern)
	named := literalSegments(pattern)
	root := filepath.Join(dir, filepath.FromSlash(base))
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case errors.Is(err, fs.ErrPermission) && d != nil && d.IsDir() && path != root:
				return filepath.SkipDir // e.g. a database's data directory owned by another user
			}
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if path != root && skipped(d.Name()) && !named[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if isDirLink(path, d) {
			return nil
		}
		if ok, _ := doublestar.Match(pattern, rel); ok {
			seen[rel] = true
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func skipped(name string) bool {
	return strings.HasPrefix(name, ".") || name == nodeModules
}

// literalSegments are the pattern's path segments without glob syntax, the
// directory names a pattern asks for by name.
func literalSegments(pattern string) map[string]bool {
	named := map[string]bool{}
	for _, seg := range strings.Split(pattern, "/") {
		if !strings.ContainsAny(seg, `*?[{\`) {
			named[seg] = true
		}
	}
	return named
}

func isDirLink(path string, d fs.DirEntry) bool {
	if d.Type()&fs.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

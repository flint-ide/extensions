package main

import (
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Limits on the index of the workspace's files.
const (
	maxFiles    = 200_000
	searchLimit = 2 * time.Second
	indexTTL    = time.Minute
)

// skippedFolders are never searched, besides every hidden folder.
var skippedFolders = map[string]bool{"node_modules": true, "vendor": true, "venv": true}

// source is a file of a trusted folder.
type source struct {
	root string
	rel  string // with forward slashes
}

func (s source) path() string { return filepath.Join(s.root, filepath.FromSlash(s.rel)) }

// index has the files of the trusted folders by name.
type index map[string][]source

// newIndex reads the names of the files in roots. Links are not followed, so
// nothing outside the folders gets in.
func newIndex(roots []string, now func() time.Time) index {
	x := index{}
	deadline := now().Add(searchLimit)
	n := 0
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return nil // a folder that can't be read is left out
			case d.IsDir():
				if now().After(deadline) {
					return filepath.SkipAll
				}
				if p != root && (strings.HasPrefix(d.Name(), ".") || skippedFolders[d.Name()]) {
					return filepath.SkipDir
				}
				return nil
			case !d.Type().IsRegular():
				return nil
			}
			if n++; n > maxFiles {
				return filepath.SkipAll
			}
			if rel, err := filepath.Rel(root, p); err == nil {
				x[d.Name()] = append(x[d.Name()], source{root, filepath.ToSlash(rel)})
			}
			return nil
		})
	}
	return x
}

var (
	// Parts of an address that name no folder. What follows is a path from
	// the top of a web server, or from the top of the project (webpack, app)
	// or of the machine (file).
	webOrigin = regexp.MustCompile(`(?i)^https?://[^/]*/`)
	bundle    = regexp.MustCompile(`(?i)^(?:webpack|webpack-internal|app|file)://[^/]*/`)
	drive     = regexp.MustCompile(`^[A-Za-z]:/`)
)

// framePaths are the ways a frame names its file, as paths without what
// differs between the machine that ran it and this one. The bool says that
// the path starts at the top.
func framePaths(f frame) map[string]bool {
	out := map[string]bool{}
	add := func(p string) {
		p = strings.ReplaceAll(p, `\`, "/")
		p, _, _ = strings.Cut(p, "?") // webpack adds a hash
		short := webOrigin.ReplaceAllString(p, "")
		short = drive.ReplaceAllString(bundle.ReplaceAllString(short, "/"), "/")
		clean := strings.TrimPrefix(path.Clean("/"+short), "/") // no way up from the top
		if clean != "" {
			out[clean] = out[clean] || strings.HasPrefix(short, "/")
		}
	}
	i := strings.LastIndex(f.Module, ".")
	if i > 0 && f.Filename != "" && !strings.ContainsAny(f.Module+f.Filename+f.AbsPath, `/\`) {
		// Java and its relatives: the package is in the module, and only the
		// file's name in the frame.
		add(strings.ReplaceAll(f.Module[:i], ".", "/") + "/" + f.Filename)
		return out
	}
	add(f.Filename)
	add(f.AbsPath)
	return out
}

// find is the file of a frame: the one whose path has the most of its last
// parts in common with the frame's. One equal name proves nothing, unless it
// is all there is of one of the two paths. Between equals there is no telling.
func (x index) find(f frame) (source, bool) {
	var best source
	score, tie := 0, false
	for p, absolute := range framePaths(f) {
		parts := strings.Split(p, "/")
		for _, s := range x[parts[len(parts)-1]] {
			rel := strings.Split(s.rel, "/")
			n := 0
			for n < len(parts) && n < len(rel) && parts[len(parts)-1-n] == rel[len(rel)-1-n] {
				n++
			}
			whole := n == len(rel)
			if n < 2 && !(whole && absolute) && n < len(parts) {
				continue
			}
			sc := 2 * n
			if whole {
				sc++ // nothing in the workspace's path speaks against it
			}
			switch {
			case sc > score:
				best, score, tie = s, sc, false
			case sc == score && s != best:
				tie = true
			}
		}
	}
	if tie {
		return source{}, false
	}
	return best, score > 0
}

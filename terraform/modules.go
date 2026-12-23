package main

import (
	"cmp"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Limits on the search for modules: a folder is searched on every refresh of
// the panel, and Flint waits at most 5 seconds for the answer.
const (
	maxModules  = 500
	maxFolders  = 50_000
	maxDepth    = 12
	maxTFFile   = 1 << 20 // bytes of a file read for its module calls
	searchLimit = 3 * time.Second
)

// skippedFolders are never searched, besides every hidden folder
// (.terraform, .git, .terragrunt-cache).
var skippedFolders = map[string]bool{"node_modules": true, "vendor": true}

// module is a folder Terraform or OpenTofu can run in.
type module struct {
	Dir   string // absolute
	Label string // the path inside the workspace folder
	// Tofu: the folder has .tofu files, which only OpenTofu reads.
	Tofu bool
	// Initialized: init ran here (it left its data folder).
	Initialized bool
	// Changed is when a configuration file was last saved.
	Changed time.Time
}

// localSource matches a module call's source inside the repository.
var localSource = regexp.MustCompile(`(?m)^[^#\n]*\bsource[ \t]*=[ \t]*"(\.\.?(?:/[^"$]*)?)"`)

// isConfig: a file Terraform or OpenTofu reads as configuration.
func isConfig(name string) (config, tofu bool) {
	switch {
	case strings.HasSuffix(name, ".tofu"), strings.HasSuffix(name, ".tofu.json"):
		return true, true
	case strings.HasSuffix(name, ".tf"), strings.HasSuffix(name, ".tf.json"):
		return true, false
	}
	return false, false
}

// findModules lists the root modules in roots: folders with configuration
// that no other folder calls as a module, or that were initialized (someone
// ran Terraform there). dataDir is TF_DATA_DIR ("" for .terraform).
func findModules(roots []string, dataDir string, now func() time.Time) []module {
	deadline := now().Add(searchLimit)
	found := map[string]*module{}
	called := map[string]bool{}
	folders := 0
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				folders++
				if folders > maxFolders || now().After(deadline) {
					return filepath.SkipAll
				}
				if path != root && (strings.HasPrefix(d.Name(), ".") || skippedFolders[d.Name()] || depth(root, path) > maxDepth) {
					return filepath.SkipDir
				}
				return nil
			}
			config, tofu := isConfig(d.Name())
			if !config || !d.Type().IsRegular() {
				return nil
			}
			dir := filepath.Dir(path)
			m := found[dir]
			if m == nil {
				m = &module{Dir: dir, Label: label(root, dir, len(roots) > 1), Initialized: initialized(dir, dataDir)}
				found[dir] = m
			}
			m.Tofu = m.Tofu || tofu
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if info.ModTime().After(m.Changed) {
				m.Changed = info.ModTime()
			}
			if info.Size() <= maxTFFile {
				for _, src := range localSources(path) {
					called[filepath.Join(dir, filepath.FromSlash(src))] = true
				}
			}
			return nil
		})
	}
	var out []module
	for dir, m := range found {
		if m.Initialized || !called[dir] {
			out = append(out, *m)
		}
	}
	slices.SortFunc(out, func(a, b module) int { return cmp.Compare(a.Label, b.Label) })
	return out[:min(len(out), maxModules)]
}

func depth(root, path string) int {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return maxDepth + 1
	}
	return strings.Count(rel, string(filepath.Separator)) + 1
}

// label is the module's path in its workspace folder; with several folders
// open, the folder's name comes first.
func label(root, dir string, several bool) string {
	rel, err := filepath.Rel(root, dir)
	switch {
	case err != nil || rel == ".":
		return filepath.Base(root)
	case several:
		return filepath.Join(filepath.Base(root), rel)
	}
	return rel
}

func initialized(dir, dataDir string) bool {
	data := filepath.Join(dir, cmp.Or(dataDir, ".terraform"))
	if filepath.IsAbs(dataDir) {
		// One data folder for every module says nothing about this one.
		data = filepath.Join(dir, ".terraform.lock.hcl")
	}
	_, err := os.Stat(data)
	return err == nil
}

func localSources(path string) []string {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range localSource.FindAllSubmatch(text, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

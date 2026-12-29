package runtime

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/bornholm/amoxtli/ontology/code"
)

// findGoModules returns a function reading the module of a file in the go.mod
// above it. The path of a source is either absolute or relative to a base
// directory (see "add --base-dir"), which is not kept: it is then looked for in
// the root of the workspace.
//
// What it finds is remembered: a go.mod added later is only seen by the next
// process.
func findGoModules(root string) func(source *url.URL) (code.GoModule, bool) {
	var known sync.Map

	return func(source *url.URL) (code.GoModule, bool) {
		if source.Scheme != "file" {
			return code.GoModule{}, false
		}

		directory := path.Dir(source.Path)
		found, exists := known.Load(directory)
		if !exists {
			modulePath, moduleRoot := goModule("", directory)
			if modulePath == "" && root != "" {
				modulePath, moduleRoot = goModule(root, directory)
			}
			found = code.GoModule{Path: modulePath, Root: &url.URL{Scheme: "file", Path: moduleRoot}}
			known.Store(directory, found)
		}

		module := found.(code.GoModule)

		return module, module.Path != ""
	}
}

// goModule returns the path of the innermost module holding a directory, and
// the directory of its go.mod, both slash-separated and relative to base.
func goModule(base, directory string) (modulePath, moduleRoot string) {
	if info, err := os.Stat(filepath.Join(base, filepath.FromSlash(directory))); err != nil || !info.IsDir() {
		return "", ""
	}

	for {
		content, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(directory), "go.mod"))
		if err == nil {
			return modulePathOf(string(content)), directory
		}

		parent := path.Dir(directory)
		if parent == directory {
			return "", ""
		}
		directory = parent
	}
}

// modulePathOf reads the module directive of a go.mod.
func modulePathOf(content string) string {
	for line := range strings.Lines(content) {
		line, _, _ = strings.Cut(line, "//")
		if words := strings.Fields(line); len(words) == 2 && words[0] == "module" {
			if unquoted, err := strconv.Unquote(words[1]); err == nil {
				return unquoted
			}
			return words[1]
		}
	}
	return ""
}

package runtime

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bornholm/amoxtli/ontology/code"
)

// findGoModules returns a function reading the module of a file in the go.mod
// above it. The path of a source is either absolute or relative to a base
// directory (see "add --base-dir"), which is not kept. The root of the workspace
// is tried first: a relative path must not lead out of it.
func findGoModules(root string) func(source *url.URL) (code.GoModule, bool) {
	return func(source *url.URL) (code.GoModule, bool) {
		if source.Scheme != "file" || source.Host != "" {
			return code.GoModule{}, false
		}

		for _, base := range []string{root, ""} {
			// The file tells whether it is the right base: directories with the
			// same name are common.
			if info, err := os.Stat(filepath.Join(base, filepath.FromSlash(source.Path))); err != nil || info.IsDir() {
				continue
			}
			modulePath, moduleRoot := goModule(base, path.Dir(source.Path))
			return code.GoModule{Path: modulePath, Root: &url.URL{Scheme: "file", Path: moduleRoot}}, modulePath != ""
		}

		return code.GoModule{}, false
	}
}

// goModule returns the path of the innermost module holding a directory, and
// the directory of its go.mod, both slash-separated and relative to base.
func goModule(base, directory string) (modulePath, moduleRoot string) {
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

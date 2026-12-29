package runtime

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestFindGoModules(t *testing.T) {
	root := t.TempDir()
	for path, content := range map[string]string{
		"go.mod":           "// Not a module line.\nmodule   \"example.net/app\"\n\ngo 1.27\n",
		"main.go":          "",
		"store/x.go":       "",
		"tools/go.mod":     "module example.net/tools // some tools\n",
		"tools/gen/x.go":   "",
		"broken/go.mod":    "go 1.27\n",
		"broken/inside.go": "",
	} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	find := findGoModules(root)
	slashed := filepath.ToSlash(root)

	for _, tc := range []struct{ scheme, path, module, moduleRoot string }{
		{"file", "/main.go", "example.net/app", "/"},
		{"file", "/store/x.go", "example.net/app", "/"},
		{"file", "/tools/gen/x.go", "example.net/tools", "/tools"},
		{"file", slashed + "/store/x.go", "example.net/app", slashed},
		{"file", slashed + "/tools/gen/x.go", "example.net/tools", slashed + "/tools"},
		{"file", "/broken/inside.go", "", ""},
		// Relative to another directory.
		{"file", "/other.go", "", ""},
		{"file", "/store/other.go", "", ""},
		{"https", "/store/x.go", "", ""},
	} {
		module, ok := find(&url.URL{Scheme: tc.scheme, Path: tc.path})
		if ok != (tc.module != "") || module.Path != tc.module || (ok && module.Root.Path != tc.moduleRoot) {
			t.Errorf("%s: expected %q in %q, got %+v", tc.path, tc.module, tc.moduleRoot, module)
		}
	}

	if module, ok := find(&url.URL{Scheme: "file", Host: "host", Path: "/store/x.go"}); ok {
		t.Errorf("unexpected module on another host: %+v", module)
	}

	// A path relative to the workspace wins over the same one from the root of
	// the machine, here that of another module.
	inner := filepath.Join(root, root, "tools", "gen")
	if err := os.MkdirAll(inner, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "x.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if module, ok := find(&url.URL{Scheme: "file", Path: slashed + "/tools/gen/x.go"}); !ok || module.Path != "example.net/app" {
		t.Errorf("unexpected module: %+v", module)
	}
}

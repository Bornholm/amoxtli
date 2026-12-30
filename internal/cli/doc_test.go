package cli

import (
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

// A batch deletion removes the documents matching the filters, and no other.
func TestDocDeleteFilters(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		left []string
	}{
		"source pattern":                 {[]string{"--source-like", "/docs/old/"}, []string{"file:///docs/new/a.md", "file:///docs/new/b.md"}},
		"source pattern in a collection": {[]string{"--source-like", "/docs/old/", "-c", "default"}, []string{"file:///docs/new/a.md", "file:///docs/new/b.md"}},
		"orphaned in a collection":       {[]string{"--orphaned", "-c", "default"}, []string{"file:///docs/new/a.md", "file:///docs/new/b.md", "file:///docs/old/a.md", "file:///docs/old/b.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			mustRunCLI(t, "-C", root, "init")
			for _, path := range []string{"old/a.md", "old/b.md", "new/a.md", "new/b.md"} {
				writeFile(t, filepath.Join(root, "docs", path), "# Title\n\n"+path+"\n")
			}
			mustRunCLI(t, "-C", root, "sync", "--base-dir", root, filepath.Join(root, "docs"))

			mustRunCLI(t, append([]string{"-C", root, "doc", "delete", "--yes"}, tc.args...)...)

			if left := slices.Sorted(maps.Keys(listedSources(t, root))); !slices.Equal(left, tc.left) {
				t.Errorf("expected %q, got %q", tc.left, left)
			}
		})
	}
}

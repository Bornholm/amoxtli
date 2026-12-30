package cli

import (
	"encoding/json"
	"maps"
	"path"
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
			for _, file := range []string{"old/a.md", "old/b.md", "new/a.md", "new/b.md"} {
				writeFile(t, filepath.Join(root, "docs", file), "# Title\n\n"+file+"\n")
			}
			mustRunCLI(t, "-C", root, "sync", "--base-dir", root, filepath.Join(root, "docs"))

			mustRunCLI(t, append([]string{"-C", root, "doc", "delete", "--yes"}, tc.args...)...)

			if left := slices.Sorted(maps.Keys(listedSources(t, root))); !slices.Equal(left, tc.left) {
				t.Errorf("expected %q, got %q", tc.left, left)
			}
		})
	}
}

// The metadata filters select the documents to list, together with the other
// options, and the total only counts those.
func TestDocListFilters(t *testing.T) {
	root := t.TempDir()
	mustRunCLI(t, "-C", root, "init")
	for _, file := range []string{"old/a.md", "new/a.md", "new/b.md"} {
		writeFile(t, filepath.Join(root, "docs", file), "# Title\n\n"+file+"\n")
	}
	// Indexed without any external converter, as Markdown is.
	writeFile(t, filepath.Join(root, "docs", "old/b.go"), "package old\n\n// B does nothing.\nfunc B() {}\n")
	mustRunCLI(t, "-C", root, "sync", "--base-dir", root, filepath.Join(root, "docs"))

	for name, tc := range map[string]struct {
		args  []string
		total int
		want  []string
	}{
		"equal":             {[]string{"--filter", "extension=md"}, 3, []string{"new/a.md", "new/b.md", "old/a.md"}},
		"several":           {[]string{"--filter", "extension=md", "--filter", "filename!=a.md"}, 1, []string{"new/b.md"}},
		"date":              {[]string{"--filter", "indexed_at<2020-01-01T00:00:00Z"}, 0, nil},
		"absent":            {[]string{"--filter", "!extension"}, 0, nil},
		"with a source":     {[]string{"--filter", "extension=md", "--source-like", "/old/"}, 1, []string{"old/a.md"}},
		"with a collection": {[]string{"--filter", "extension=go", "-c", "default"}, 1, []string{"old/b.go"}},
		"orphaned":          {[]string{"--filter", "extension=md", "--orphaned"}, 0, nil},
		"second page":       {[]string{"--filter", "extension=md", "--limit", "2", "--page", "2"}, 3, []string{"old/a.md"}},
		"descending":        {[]string{"--filter", "extension=md", "--sort", "source", "--order", "desc"}, 3, []string{"old/a.md", "new/b.md", "new/a.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			output := mustRunCLI(t, append([]string{"-C", root, "--json", "doc", "list"}, tc.args...)...)

			var listed struct {
				Total     int       `json:"total"`
				Documents []docInfo `json:"documents"`
			}
			if err := json.Unmarshal([]byte(output), &listed); err != nil {
				t.Fatalf("could not parse %q: %v", output, err)
			}

			var got []string
			for _, d := range listed.Documents {
				dir, file := path.Split(d.Source)
				got = append(got, path.Join(path.Base(dir), file))
			}
			if listed.Total != tc.total || !slices.Equal(got, tc.want) {
				t.Errorf("expected %q of %d, got %q of %d", tc.want, tc.total, got, listed.Total)
			}
		})
	}
}

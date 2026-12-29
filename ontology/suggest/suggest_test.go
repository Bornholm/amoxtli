package suggest_test

import (
	"fmt"
	"net/url"
	"slices"
	"testing"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology/suggest"
)

func document(t *testing.T, path, content string) model.Document {
	t.Helper()
	doc, err := markdown.Parse([]byte(content))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	doc.SetSource(&url.URL{Scheme: "file", Path: path})
	return doc
}

// TestGroups checks that a document is read by the rule of its folder, and by
// no other.
func TestGroups(t *testing.T) {
	pages := "---\ntitle: %d\nauthor: a%d\nstatus: s%d\n---\n"
	projects := "---\ntitle: %d\nclient: c%d\nbudget: %d\n---\n"

	for name, tc := range map[string]struct {
		// folders hold the content of their documents.
		folders map[string]string
		rules   []string
	}{
		"at the root":        {map[string]string{"/": pages, "/projects/": projects}, []string{"/*.md", "projects/**/*.md"}},
		"in a folder":        {map[string]string{"/docs/": pages, "/docs/projects/": projects}, []string{"docs/*.md", "docs/projects/**/*.md"}},
		"alike":              {map[string]string{"/": pages, "/more/": pages}, []string{""}},
		"special characters": {map[string]string{"/a*b/": pages, "/axb/": projects, "/[c]/": pages, "/d?\\/": pages}, []string{`\[c]/**/*.md`, `a\*b/**/*.md`, "axb/**/*.md", `d\?\\/**/*.md`}},
	} {
		t.Run(name, func(t *testing.T) {
			survey := &suggest.Survey{}
			var documents []model.Document
			for folder, content := range tc.folders {
				for i := range 4 {
					doc := document(t, fmt.Sprintf("%s%d.md", folder, i), fmt.Sprintf(content, i, i%2, i%3))
					if err := survey.Add(doc); err != nil {
						t.Fatalf("%+v", err)
					}
					documents = append(documents, doc)
				}
			}

			rules := survey.Draft(suggest.Options{}).ExtractRules()

			var patterns []string
			for _, rule := range rules {
				pattern := ""
				if rule.Match != nil {
					pattern = fmt.Sprint(rule.Match)
				}
				patterns = append(patterns, pattern)
			}
			slices.Sort(patterns)
			if !slices.Equal(patterns, tc.rules) {
				t.Errorf("expected the patterns %q, got %q", tc.rules, patterns)
			}

			for _, doc := range documents {
				matching := 0
				for _, rule := range rules {
					if rule.Match == nil || rule.Match.Match(doc) {
						matching++
					}
				}
				if matching != 1 {
					t.Errorf("%s is read by %d rules", doc.Source(), matching)
				}
			}
		})
	}
}

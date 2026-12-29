package documents_test

import (
	"context"
	"net/url"
	"slices"
	"testing"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/documents"
	"github.com/bornholm/amoxtli/ontology/query"
)

type facts []ontology.Fact

func (f facts) ListFacts(_ context.Context, s ontology.Selection) ([]ontology.Fact, error) {
	var selected []ontology.Fact
	for _, fact := range f {
		object, _ := fact.Object.(ontology.EntityRef)
		if (len(s.Relations) == 0 || slices.Contains(s.Relations, fact.Relation)) &&
			(len(s.Subjects) == 0 || slices.Contains(s.Subjects, fact.Subject.ID)) &&
			(len(s.Objects) == 0 || slices.Contains(s.Objects, object.ID)) {
			selected = append(selected, fact)
		}
	}
	return selected, nil
}

func TestModel(t *testing.T) {
	ctx := context.Background()

	schema, err := ontology.NewSchema(append(documents.Declarations(), ontology.Type("Project"))...)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	if err := documents.Rules().Validate(schema); err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	var stated facts
	for path, content := range map[string]string{
		"/a/b.md":  "---\ntitle: Notes\nAuthor: Ada\ntags: [Search, Go]\ndate: 2023-05-02\ntype: guide\n---\n\n[Next](../a-b.md)\n",
		"/a-b.md":  "---\nauteurs: [Ada, Linus]\nCategories: search\ndate: 2021-01-01\n---\n\n# Notes\n",
		"/main.go": "",
	} {
		doc, err := markdown.Parse([]byte(content))
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		doc.SetSource(&url.URL{Scheme: "file", Path: path})
		if path == "/main.go" {
			doc.SetMetadata(map[string]any{"type": "code", "title": "main"})
		}

		extraction, err := ontology.Extract(ctx, schema, doc, documents.Rules())
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		if len(extraction.Issues) > 0 {
			t.Errorf("%s: unexpected issues: %v", path, extraction.Issues)
		}
		stated = append(stated, extraction.Facts...)
	}

	for text, want := range map[string][]string{
		// Two documents with the same title, and paths with the same slug.
		`MATCH (d)-[:title]->(x) RETURN d`:                                                                     {"file:///a-b.md", "file:///a/b.md"},
		`MATCH (d)-[:topic]->({name: "search"}) WHERE d.date > "2022" RETURN d`:                                {"file:///a/b.md"},
		`MATCH (d {title: "Notes"})-[:author]->(p) RETURN p`:                                                   {"Ada", "Linus"},
		`MATCH (d)-[:cites]->(e) RETURN e`:                                                                     {"file:///a-b.md"},
		`MATCH (d:Document {name: "file:///a-b.md"})-[:author]->(p) RETURN p`:                                  {"Ada", "Linus"},
		`MATCH (d)-[:author]->(p {name: "Linus"}), (d)-[:topic]->(t), (e)-[:topic]->(t) WHERE e <> d RETURN e`: {"file:///a/b.md"},
	} {
		q, err := query.Parse(text)
		if err != nil {
			t.Fatalf("%s: unexpected error: %+v", text, err)
		}
		result, err := query.Run(ctx, schema, stated, q)
		if err != nil {
			t.Errorf("%s: unexpected error: %+v", text, err)
			continue
		}
		var got []string
		for _, row := range result.Rows {
			got = append(got, row.Values[0].String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: expected %q, got %q", text, want, got)
		}
	}
}

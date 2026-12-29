package code_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/code"
	"github.com/bornholm/amoxtli/ontology/documents"
	"github.com/bornholm/amoxtli/ontology/query"
	"github.com/bornholm/amoxtli/sourcecode"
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

// TestModel checks the facts of a small module, along with the model of the
// documents.
func TestModel(t *testing.T) {
	ctx := context.Background()

	schema, err := ontology.NewSchema(append(documents.Declarations(), code.Declarations()...)...)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	contents := map[string]string{
		"file:///app/store/store.go": "package store\n\nimport \"errors\"\n\n// Open opens.\nfunc Open() error { return check() }\n\nfunc open() error { return errors.New(\"\") }\n",
		"file:///app/store/check.go": "package store\n\nfunc check() error { return open() }\n",
		"file:///app/main.go":        "package main\n\nimport \"example.net/app/store\"\n\nfunc main() { store.Open(); store.Open() }\n",
	}

	var stated facts
	for source, content := range contents {
		doc, err := sourcecode.Parse(source, []byte(content))
		if err != nil {
			t.Fatalf("%+v", err)
		}
		doc.SetSource(parseURL(t, source))

		extraction, err := ontology.Extract(ctx, schema, doc, documents.Rules(), code.Extractor(reader(t)))
		if err != nil || len(extraction.Issues) > 0 {
			t.Fatalf("unexpected issues: %+v, %+v", extraction, err)
		}

		// A symbol leads to its own section.
		for _, fact := range extraction.Facts {
			if fact.Relation == code.RelationInPackage && fact.Evidence.Section != "" {
				t.Errorf("unexpected section for the whole file: %+v", fact)
			}
			if fact.Relation != code.RelationDeclares {
				continue
			}
			var section model.Section
			_ = model.WalkSections(doc, func(s model.Section) error {
				if s.ID() == fact.Evidence.Section {
					section = s
				}
				return nil
			})
			name := fact.Object.String()
			if section == nil || section.Level() == 0 {
				t.Errorf("%s: unexpected section: %+v", name, section)
			} else if text, _ := section.Content(); !strings.Contains(string(text), "func "+name[strings.LastIndex(name, ".")+1:]+"()") {
				t.Errorf("%s: unexpected section: %s", name, text)
			}
		}
		stated = append(stated, extraction.Facts...)
	}

	for text, want := range map[string][]string{
		`MATCH (f:File)-[:in_module]->({name: "example.net/app"}) RETURN f.path`:                                     {"/app/main.go", "/app/store/check.go", "/app/store/store.go"},
		`MATCH (f)-[:in_package]->({name: "example.net/app/store"}) RETURN f.path`:                                   {"/app/store/check.go", "/app/store/store.go"},
		`MATCH (f)-[:imports]->(p) RETURN f.path, p`:                                                                 {"/app/main.go example.net/app/store", "/app/store/store.go errors"},
		`MATCH (f)-[:declares]->({short_name: "Open"}) RETURN f`:                                                     {"file:///app/store/store.go"},
		`MATCH (a)-[:calls]->({name: "example.net/app/store.Open"}) RETURN a`:                                        {"example.net/app.main"},
		`MATCH (a)-[:calls]->({name: "example.net/app/store.open"}) RETURN a`:                                        {"example.net/app/store.check"},
		`MATCH (a)-[:calls]->(b)-[:calls]->(c)-[:calls]->(d {name: "errors.New"}) RETURN a, b, c`:                    {"example.net/app/store.Open example.net/app/store.check example.net/app/store.open"},
		`MATCH (:File {name: "file:///app/main.go"})-[:declares]->(s:Symbol {kind: "function"}) RETURN s.short_name`: {"main"},
	} {
		q, err := query.Parse(text)
		if err != nil {
			t.Fatalf("%s: %+v", text, err)
		}
		result, err := query.Run(ctx, schema, stated, q)
		if err != nil {
			t.Fatalf("%s: %+v", text, err)
		}
		var rows []string
		for _, row := range result.Rows {
			var cells []string
			for _, value := range row.Values {
				cells = append(cells, value.String())
			}
			rows = append(rows, strings.Join(cells, " "))
		}
		slices.Sort(rows)
		if !slices.Equal(rows, want) {
			t.Errorf("%s: expected %q, got %q", text, want, rows)
		}
	}
}

func TestResolve(t *testing.T) {
	schema, err := ontology.NewSchema(code.Declarations()...)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	for mention, want := range map[string]string{
		"file:///a.go":   "[File]",
		"errors":         "[Module Package]",
		"errors.New":     "[Module Package Symbol]",
		"PostgreSQL 17.": "[]",
	} {
		known := []string{}
		for _, def := range schema.Types() {
			if ref, err := schema.Resolve(context.Background(), def.Name, mention); err == nil && ref.ID == mention {
				known = append(known, def.Name)
			}
		}
		if got := fmt.Sprint(known); got != want {
			t.Errorf("%q: expected %s, got %s", mention, want, got)
		}
	}
}

func TestExtractor(t *testing.T) {
	schema, err := ontology.NewSchema(code.Declarations()...)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	extract := func(metadata map[string]any, content string) *ontology.Extraction {
		doc, err := markdown.Parse([]byte(content))
		if err != nil {
			t.Fatalf("%+v", err)
		}
		doc.SetSource(parseURL(t, "file:///app/a.go"))
		doc.SetMetadata(metadata)
		extraction, err := ontology.Extract(context.Background(), schema, doc, code.Extractor(reader(t)))
		if err != nil {
			t.Fatalf("%+v", err)
		}
		return extraction
	}

	for _, metadata := range []map[string]any{nil, {"language": "go"}, {"type": "code", "language": "php"}, {"type": "code", "language": 1}} {
		if got := extract(metadata, "package a"); len(got.Facts)+len(got.Issues) > 0 {
			t.Errorf("%v: unexpected facts: %+v", metadata, got)
		}
	}

	// A broken file does not fail its indexing, and is reported.
	isGo := map[string]any{"type": "code", "language": "go"}
	if got := extract(isGo, "package a\nfunc fine() {}\nfunc ("); len(got.Issues) != 1 || len(got.Facts) < 5 {
		t.Errorf("unexpected extraction: %+v", got)
	}
	if got := extract(isGo, "nothing"); len(got.Issues) != 1 || len(got.Facts) != 0 {
		t.Errorf("unexpected extraction: %+v", got)
	}
}

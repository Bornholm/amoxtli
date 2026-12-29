package yamlconfig_test

import (
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/extract"
	"github.com/bornholm/amoxtli/ontology/yamlconfig"
	"github.com/pkg/errors"
)

const complete = `
types:
  - name: Project
  - name: Person
  - name: Software
  - name: Database
    subtype_of: Software
    closed: true
    entities:
      - {id: postgresql, label: PostgreSQL, aliases: [Postgres]}
relations:
  - {name: uses, from: Project, to: Software}
  - {name: manager, from: Project, to: Person, single_valued: true}
attributes:
  - {name: budget, from: Project, kind: number}
rules:
  - name: sheets
    match:
      source: projects/**/*.md
      where: [type=sheet]
    subject:
      type: Project
      value: {first: [{metadata: title}, {heading: 1}]}
    observed_at: {metadata: date}
    date_layouts: [02/01/2006]
    facts:
      - relation: uses
        values: {list_under: [Tools, Software], split: [","]}
      - relation: budget
        values: {const: ["3"]}
  - name: managers
    each: {rows: [Project, Manager]}
    subject: {type: Project, value: {field: Project}}
    facts:
      - relation: manager
        values: {field: Manager}
        from: {field: Start}
        to: {field: End}
        ongoing: true
        ongoing_texts: [present]
  - name: mentions
    each: {matches: 'by (?P<who>\w+)'}
    subject: {type: Project, value: {source_path: '([^/]+)\.md$'}}
    facts:
      - {relation: manager, values: {field: who}}
`

// TestParse checks that the YAML form gives what the Go one does.
func TestParse(t *testing.T) {
	config, err := yamlconfig.Parse(strings.NewReader(complete))
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	schema, err := ontology.NewSchema(
		ontology.Type("Project"),
		ontology.Type("Person"),
		ontology.Type("Software"),
		ontology.Type("Database", ontology.SubtypeOf("Software"), ontology.Closed(),
			ontology.WithEntities(ontology.Entity{ID: "postgresql", Label: "PostgreSQL", Aliases: []string{"Postgres"}})),
		ontology.Relation("uses", "Project", "Software"),
		ontology.Relation("manager", "Project", "Person", ontology.SingleValued()),
		ontology.Attribute("budget", "Project", ontology.KindNumber),
	)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	if !reflect.DeepEqual(config.Schema, schema) {
		t.Errorf("expected the schema %+v, got %+v", schema, config.Schema)
	}

	rules := extract.Rules{
		{
			Name:    "sheets",
			Match:   extract.All(extract.SourceGlob("projects/**/*.md"), extract.Where(index.Eq("type", "sheet"))),
			Subject: extract.Entity("Project", extract.First(extract.Metadata("title"), extract.Heading(1))),
			Facts: []extract.FactRule{
				{Relation: "uses", Values: extract.Split(extract.ListUnder("Tools", "Software"), ",")},
				{Relation: "budget", Values: extract.Const("3")},
			},
			ObservedAt:  extract.Metadata("date"),
			DateLayouts: []string{"02/01/2006"},
		},
		{
			Name:    "managers",
			Each:    extract.Rows("Project", "Manager"),
			Subject: extract.Entity("Project", extract.Field("Project")),
			Facts: []extract.FactRule{{
				Relation: "manager", Values: extract.Field("Manager"),
				From: extract.Field("Start"), To: extract.Field("End"), Ongoing: true, OngoingTexts: []string{"present"},
			}},
		},
		{
			Name:    "mentions",
			Each:    extract.Matches(`by (?P<who>\w+)`),
			Subject: extract.Entity("Project", extract.SourcePath(`([^/]+)\.md$`)),
			Facts:   []extract.FactRule{{Relation: "manager", Values: extract.Field("who")}},
		},
	}
	if !reflect.DeepEqual(config.Extractors, []ontology.Extractor{rules}) {
		t.Errorf("unexpected extractors: %+v", config.Extractors)
	}
	if !reflect.DeepEqual(config.Rules, rules) {
		t.Errorf("expected the rules\n%+v\ngot\n%+v", rules, config.Rules)
	}
}

// TestParseModels checks that a file adds to the models it extends.
func TestParseModels(t *testing.T) {
	calls := 0
	places := yamlconfig.WithModel("places",
		[]ontology.Declaration{ontology.Type("Place")},
		ontology.ExtractorFunc(func(context.Context, *ontology.Schema, model.Document, func(ontology.Fact) error) error {
			calls++
			return nil
		}),
	)
	const rules = "relations: [{name: written_in, from: Document, to: Place}]\n" +
		"rules: [{name: where, subject: {type: Document, value: {source: true}}, facts: [{relation: written_in, values: {metadata: place}}]}]\n"

	for extends, want := range map[string]struct{ extractors, rules int }{
		"extends: documents":                      {1, 0},
		"extends: [documents, places]\n" + rules:  {3, 1},
		"extends: [places]\ntypes: [{name: Own}]": {1, 0},
		"extends: []\ntypes: [{name: Own}]":       {0, 0},
		"extends:\ntypes: [{name: Own}]":          {0, 0},
		"extends: ''\ntypes: [{name: Own}]":       {0, 0},
	} {
		config, err := yamlconfig.Parse(strings.NewReader(extends), places)
		if err != nil {
			t.Fatalf("%s: %+v", extends, err)
		}
		if len(config.Extractors) != want.extractors || len(config.Rules) != want.rules {
			t.Errorf("%s: unexpected configuration: %+v", extends, config)
		}
		if want.rules == 0 {
			continue
		}

		doc, err := markdown.Parse([]byte("---\ntitle: Notes\nplace: Dijon\n---\n"))
		if err != nil {
			t.Fatalf("%+v", err)
		}
		doc.SetSource(&url.URL{Scheme: "file", Path: "/a.md"})
		extraction, err := ontology.Extract(context.Background(), config.Schema, doc, config.Extractors...)
		if err != nil || len(extraction.Facts) != 2 || calls != 1 {
			t.Errorf("unexpected extraction: %+v, %+v", extraction, err)
		}
	}
}

func TestParseErrors(t *testing.T) {
	change := func(old, replacement string) string {
		t.Helper()
		if strings.Count(complete, old) == 0 {
			t.Fatalf("%q is not in the configuration", old)
		}
		return strings.Replace(complete, old, replacement, 1)
	}

	for _, tc := range []struct {
		content string
		is      error
		want    string
	}{
		{change("subtype_of", "subtypeof"), nil, "subtypeof"},
		{"extends: books\n" + complete, ontology.ErrInvalidSchema, `unknown model "books" (known: documents)`},
		{"extends: [documents, books]\n" + complete, ontology.ErrInvalidSchema, `unknown model "books"`},
		{"extends: [documents, documents]\n" + complete, ontology.ErrInvalidSchema, "given twice"},
		{"extends: {documents: true}\n" + complete, nil, "cannot unmarshal"},
		{"extends: documents\ntypes: [{name: Topic}]\n", ontology.ErrInvalidSchema, "declared twice"},
		{change("kind: number", "kind: entity"), ontology.ErrInvalidSchema, "among the relations"},
		{change("to: Software", "to: Planet"), ontology.ErrInvalidSchema, "Planet"},
		{change("{metadata: date}", "{metadata: date, heading: 1}"), extract.ErrInvalidRule, `rule 1 "sheets": observed_at: expected one of`},
		{change("{metadata: date}", "{}"), extract.ErrInvalidRule, "got 0"},
		{change("{field: Manager}", "{field: Manager, heading: 7, split: [',']}"), extract.ErrInvalidRule, "manager.values"},
		{change("rows: [Project, Manager]", "rows: []"), extract.ErrInvalidRule, "either rows or matches"},
		{change("relation: uses", "relation: owns"), extract.ErrInvalidRule, `unknown relation "owns"`},
		{change("{heading: 1}", "{heading: 9}"), extract.ErrInvalidRule, "heading level 9"},
		{change("[type=sheet]", "['=']"), nil, "match.where"},
	} {
		_, err := yamlconfig.Parse(strings.NewReader(tc.content))
		if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.is != nil && !errors.Is(err, tc.is)) {
			t.Errorf("expected an error about %q, got %v", tc.want, err)
		}
	}
}

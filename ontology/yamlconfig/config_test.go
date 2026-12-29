package yamlconfig_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/index"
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
	if !reflect.DeepEqual(config.Rules, rules) {
		t.Errorf("expected the rules\n%+v\ngot\n%+v", rules, config.Rules)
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
		{"extends: books\n" + complete, ontology.ErrInvalidSchema, `unknown model "books"`},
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

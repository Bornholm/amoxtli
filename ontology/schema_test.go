package ontology

import (
	"context"
	"math"
	"net/url"
	"testing"

	"github.com/pkg/errors"
)

func mustSchema(t *testing.T, declarations ...Declaration) *Schema {
	t.Helper()

	schema, err := NewSchema(declarations...)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	return schema
}

func TestNewSchemaRejectsInconsistentDeclarations(t *testing.T) {
	for name, declarations := range map[string][]Declaration{
		"duplicate type":       {Type("A"), Type("A")},
		"duplicate relation":   {Type("A"), Relation("r", "A", "A"), Attribute("r", "A", KindText)},
		"type name":            {Type("a b")},
		"empty name":           {Type("")},
		"relation name":        {Type("A"), Relation("a-b", "A", "A")},
		"unknown subject":      {Type("A"), Relation("r", "B", "A")},
		"unknown object":       {Type("A"), Relation("r", "A", "B")},
		"unknown kind":         {Type("A"), Attribute("r", "A", "color")},
		"entity attribute":     {Type("A"), Attribute("r", "A", KindEntity)},
		"unknown parent":       {Type("A", SubtypeOf("B"))},
		"own parent":           {Type("A", SubtypeOf("A"))},
		"cyclic parents":       {Type("A", SubtypeOf("B")), Type("B", SubtypeOf("A")), Type("C", SubtypeOf("A"))},
		"closed without names": {Type("A", Closed())},
		"ambiguous alias":      {Type("A", WithEntities(Entity{Label: "One", Aliases: []string{"X"}}, Entity{Label: "Two", Aliases: []string{"x"}}))},
		"nameless entity":      {Type("A", WithEntities(Entity{Label: "?"}))},
		"two resolvers":        {Type("A", WithEntities(Entity{ID: "a"}), WithEntities(Entity{ID: "b"}))},
	} {
		if _, err := NewSchema(declarations...); !errors.Is(err, ErrInvalidSchema) {
			t.Errorf("%s: expected ErrInvalidSchema, got %v", name, err)
		}
	}
}

func TestSchemaResolve(t *testing.T) {
	schema := mustSchema(t,
		// Declared before its parent: the order does not matter.
		Type("Database", SubtypeOf("Software"), WithEntities(Entity{ID: "postgresql", Label: "PostgreSQL", Aliases: []string{"Postgres"}})),
		Type("Software"),
		Type("Organization", Closed(), WithEntities(Entity{ID: "efs", Label: "Établissement Français du Sang", Aliases: []string{"EFS"}})),
	)

	for _, tc := range []struct{ typeName, mention, wantType, wantID, wantLabel string }{
		{"Organization", "efs", "Organization", "efs", "Établissement Français du Sang"},
		{"Organization", " Etablissement  français du SANG ", "Organization", "efs", "Établissement Français du Sang"},
		{"Software", "postgres", "Database", "postgresql", "PostgreSQL"},
		{"Software", "Go  Lang", "Software", "go-lang", "Go Lang"},
	} {
		ref, err := schema.Resolve(context.Background(), tc.typeName, tc.mention)
		if err != nil {
			t.Errorf("%q: unexpected error: %+v", tc.mention, err)
			continue
		}
		if want := (EntityRef{tc.wantType, tc.wantID, tc.wantLabel}); ref != want {
			t.Errorf("%q: expected %#v, got %#v", tc.mention, want, ref)
		}
	}

	for _, tc := range [][2]string{{"Organization", "Unheard Of"}, {"Software", " … "}, {"Color", "red"}} {
		if ref, err := schema.Resolve(context.Background(), tc[0], tc[1]); !errors.Is(err, ErrUnknownEntity) {
			t.Errorf("%v: expected ErrUnknownEntity, got %#v, %v", tc, ref, err)
		}
	}
}

func TestSchemaResolveReportsResolverFailures(t *testing.T) {
	failure := errors.New("directory unreachable")

	schema := mustSchema(t,
		Type("Person", WithResolver(ResolverFunc(func(_ context.Context, mention string) (EntityRef, bool, error) {
			if mention == "stray" {
				return EntityRef{Type: "Other", ID: "x"}, true, nil
			}
			return EntityRef{}, false, failure
		}))),
		Type("Other"),
	)

	// Making a new entity up would split the person in two for good.
	if _, err := schema.Resolve(context.Background(), "Person", "Ada"); !errors.Is(err, failure) {
		t.Errorf("expected the error of the resolver, got %v", err)
	}

	if ref, err := schema.Resolve(context.Background(), "Person", "stray"); err == nil {
		t.Errorf("expected an entity of an unrelated type to be refused, got %#v", ref)
	}
}

func TestSlug(t *testing.T) {
	for name, want := range map[string]string{
		"Établissement Français du Sang": "etablissement-francais-du-sang",
		"E\u0301tablissement":            "etablissement",
		"  Zéphir 2 ":                    "zephir-2",
		"C":                              "c",
		"C++":                            "c++",
		"C#":                             "c#",
		"GNU/Linux":                      "gnu-linux",
		"…":                              "",
		// Marks make other letters outside the Latin script.
		"が": "が",
		"й": "й",
	} {
		if got := Slug(name); got != want {
			t.Errorf("Slug(%q): expected %q, got %q", name, want, got)
		}
	}
}

func TestSchemaValidate(t *testing.T) {
	schema := mustSchema(t,
		Type("Project"), Type("Software"), Type("Database", SubtypeOf("Software")),
		Relation("uses", "Project", "Software"),
		Attribute("budget", "Project", KindNumber),
		Attribute("delivered", "Project", KindDate),
	)

	project := EntityRef{Type: "Project", ID: "p"}
	evidence := Evidence{Source: &url.URL{Scheme: "file", Path: "/a.md"}}

	for name, fact := range map[string]Fact{
		"subtype": {Subject: project, Relation: "uses", Object: EntityRef{Type: "Database", ID: "d"}, Evidence: evidence},
		"number":  {Subject: project, Relation: "budget", Object: Number(12.5), Evidence: evidence},
		"date":    {Subject: project, Relation: "delivered", Object: Year(2024), Evidence: evidence},
	} {
		if err := schema.Validate(fact); err != nil {
			t.Errorf("%s: unexpected error: %+v", name, err)
		}
	}

	for name, fact := range map[string]Fact{
		"unknown relation": {Subject: project, Relation: "eats", Object: Text("x"), Evidence: evidence},
		"subject type":     {Subject: EntityRef{Type: "Software", ID: "s"}, Relation: "uses", Object: EntityRef{Type: "Software", ID: "d"}, Evidence: evidence},
		"object type":      {Subject: project, Relation: "uses", Object: project, Evidence: evidence},
		"object kind":      {Subject: project, Relation: "budget", Object: Text("12"), Evidence: evidence},
		"no object":        {Subject: project, Relation: "budget", Evidence: evidence},
		"no subject id":    {Subject: EntityRef{Type: "Project"}, Relation: "budget", Object: Number(1), Evidence: evidence},
		"not a number":     {Subject: project, Relation: "budget", Object: Number(math.NaN()), Evidence: evidence},
		"unknown date":     {Subject: project, Relation: "delivered", Object: Date{}, Evidence: evidence},
		"no source":        {Subject: project, Relation: "budget", Object: Number(1)},
	} {
		if err := schema.Validate(fact); !errors.Is(err, ErrInvalidFact) {
			t.Errorf("%s: expected ErrInvalidFact, got %v", name, err)
		}
	}

	reversed := Fact{Subject: project, Relation: "budget", Object: Number(1), Valid: Between(Year(2020), Year(2019)), Evidence: evidence}
	if err := schema.Validate(reversed); !errors.Is(err, ErrInvalidPeriod) {
		t.Errorf("expected ErrInvalidPeriod, got %v", err)
	}
}

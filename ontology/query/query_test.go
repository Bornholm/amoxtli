package query_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/query"
	"github.com/pkg/errors"
)

// facts is a reader over a slice, applying the selections as a store does.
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

func newSchema(t *testing.T) *ontology.Schema {
	t.Helper()

	schema, err := ontology.NewSchema(
		ontology.Type("Project"),
		ontology.Type("Tender"),
		ontology.Type("Company", ontology.WithEntities(
			ontology.Entity{ID: "acme", Label: "Acme", Aliases: []string{"Acme Corporation"}},
		)),
		ontology.Type("Person"),
		ontology.Type("Software"),
		ontology.Type("Database", ontology.SubtypeOf("Software"), ontology.WithEntities(
			ontology.Entity{Label: "PostgreSQL", Aliases: []string{"Postgres"}},
		)),
		ontology.Type("Country", ontology.WithEntities(ontology.Entity{Label: "France"}), ontology.Closed()),
		ontology.Relation("client", "Project", "Company"),
		ontology.Relation("uses", "Project", "Software"),
		ontology.Relation("manager", "Project", "Person", ontology.SingleValued()),
		ontology.Relation("employer", "Person", "Company", ontology.SingleValued()),
		ontology.Relation("works_on", "Person", "Project"),
		ontology.Relation("answers", "Company", "Tender"),
		ontology.Relation("about", "Tender", "Software"),
		ontology.Relation("country", "Company", "Country"),
		ontology.Attribute("budget", "Project", ontology.KindNumber),
		ontology.Attribute("status", "Project", ontology.KindText),
		ontology.Attribute("deadline", "Project", ontology.KindDate),
		ontology.Attribute("public", "Project", ontology.KindBool),
	)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	return schema
}

// stated builds facts as the extractors would, a document stating each line.
type stated struct {
	t      *testing.T
	schema *ontology.Schema
	facts  facts
}

func (s *stated) add(subject, relation string, object any, valid ontology.Period, observed ontology.Date) {
	s.t.Helper()

	def, _ := s.schema.Relation(relation)
	resolve := func(typeName, name string) ontology.EntityRef {
		ref, err := s.schema.Resolve(context.Background(), typeName, name)
		if err != nil {
			s.t.Fatalf("unexpected error: %+v", err)
		}
		return ref
	}

	var value ontology.Value
	switch object := object.(type) {
	case string:
		value = ontology.Text(object)
		if def.Kind == ontology.KindEntity {
			value = resolve(def.To, object)
		}
	case ontology.Value:
		value = object
	}

	fact := ontology.Fact{
		Subject: resolve(def.From, subject), Relation: relation, Object: value, Valid: valid, ObservedAt: observed,
		Evidence: ontology.Evidence{Source: &url.URL{Scheme: "file", Path: fmt.Sprintf("/%d.md", len(s.facts)+1)}},
	}
	if err := s.schema.Validate(fact); err != nil {
		s.t.Fatalf("unexpected error: %+v", err)
	}
	s.facts = append(s.facts, fact)
}

func corpus(t *testing.T) *stated {
	s := &stated{t: t, schema: newSchema(t)}
	none, unknown := ontology.Period{}, ontology.Date{}

	s.add("Boreal", "client", "Acme Corporation", none, ontology.Year(2021))
	s.add("Boreal", "uses", "Postgres", ontology.Since(ontology.Year(2020)), ontology.Year(2022))
	s.add("Boreal", "uses", "Oracle", ontology.Until(ontology.Year(2019)), ontology.Year(2022))
	s.add("Boreal", "manager", "Ada", ontology.Period{From: ontology.Year(2017)}, ontology.Year(2019))
	s.add("Boreal", "manager", "Linus", ontology.Since(ontology.Month(2021, 9)), ontology.Year(2022))
	s.add("Boreal", "budget", ontology.Number(12000), none, unknown)
	s.add("Boreal", "status", "Active", none, unknown)
	s.add("Boreal", "deadline", ontology.Month(2023, 6), none, unknown)
	s.add("Boreal", "public", ontology.Bool(true), none, unknown)
	s.add("Austral", "client", "Acme", none, ontology.Year(2018))
	s.add("Austral", "uses", "Go", none, unknown)
	s.add("Austral", "budget", ontology.Number(-5), none, unknown)
	s.add("Zenith", "client", "Umbrella", none, unknown)
	s.add("Zenith", "uses", "PostgreSQL", none, unknown)
	s.add("Umbrella", "answers", "T1", none, ontology.Day(2020, 3, 1))
	s.add("Umbrella", "answers", "T2", none, ontology.Day(2023, 5, 9))
	s.add("Umbrella", "answers", "T3", none, ontology.Day(2024, 1, 1))
	s.add("T1", "about", "Kubernetes", none, unknown)
	s.add("T2", "about", "Kubernetes", none, unknown)
	s.add("T3", "about", "Cobol", none, unknown)
	s.add("Ada", "employer", "Acme", ontology.Since(ontology.Month(2014, 9)), ontology.Year(2024))
	s.add("Ada", "works_on", "Austral", ontology.Between(ontology.Year(2010), ontology.Year(2012)), unknown)
	s.add("Ada", "works_on", "Boreal", ontology.Between(ontology.Year(2017), ontology.Year(2021)), unknown)
	s.add("Ada", "works_on", "Zenith", none, unknown)
	// Stated twice.
	s.add("Boreal", "client", "Acme", none, unknown)

	return s
}

// render writes a result a line per row, a possible one ending with "?".
func render(result *query.Result) []string {
	lines := []string{}
	for _, r := range result.Rows {
		var cells []string
		for _, value := range r.Values {
			if value == nil {
				cells = append(cells, "-")
				continue
			}
			cells = append(cells, value.String())
		}
		line := strings.Join(cells, " | ")
		if r.Certainty != ontology.Certain {
			line += " ?"
		}
		lines = append(lines, line)
	}
	return lines
}

func TestQueries(t *testing.T) {
	s := corpus(t)

	for _, tc := range []struct {
		text string
		want []string
	}{
		// The three questions the language is meant for.
		{`MATCH (p:Project)-[:client]->(:Company {name: "acme corporation"}), (p)-[:uses]->({name: "PostgreSQL"}) RETURN p`, []string{"Boreal"}},
		{`MATCH (:Company {name: "Umbrella"})-[a:answers]->(t)-[:about]->(:Software {name: "Kubernetes"}) RETURN t, a.observed ORDER BY a.observed DESC LIMIT 1`, []string{"T2 | 2023-05-09"}},
		{`MATCH (:Person {name: "Ada"})-[e:employer]->(:Company {name: "Acme"}), (:Person {name: "Ada"})-[w:works_on]->(p) WHERE since(w, e) RETURN p`, []string{"Boreal", "Zenith ?"}},

		// Paths, in both directions.
		{`match (c:Company)<-[:client]-(p:Project)-[:manager]->(m) return distinct c, m;`, []string{"Acme | Ada", "Acme | Linus"}},
		{`MATCH (a)<-[:client]-()-[:uses]->(s:Database) RETURN a, s`, []string{"Acme | PostgreSQL", "Umbrella | PostgreSQL"}},
		{`MATCH (p {id: "austral"})-[r]->(x) RETURN type(r), x`, []string{"budget | -5", "client | Acme", "uses | Go"}},
		{`MATCH (p {id: "austral"})-[r:client|:uses]->(x) RETURN r.relation AS rel, x.type ORDER BY rel DESC`, []string{"uses | Software", "client | Company"}},
		{`MATCH (a:Project)-[:client]->(c)<-[:client]-(b:Project) WHERE a <> b RETURN a, b`, []string{"Austral | Boreal", "Boreal | Austral"}},

		// Time.
		{`MATCH (p)-[m:manager]->(who) WHERE at(m, "2018") RETURN who`, []string{"Ada ?"}},
		{`MATCH (p)-[m:manager]->(who) WHERE at(m, "2022") RETURN who`, []string{"Linus"}},
		{`MATCH (p)-[m:manager]->(who) WHERE during(m, "2017", null) RETURN who, m.from, m.to`, []string{"Ada | 2017 | -", "Linus | 2021-09 | -"}},
		{`MATCH (p)-[u:uses]->(s) WHERE at(u, "2020") AND p.name = "Boreal" RETURN s`, []string{"PostgreSQL"}},
		{`MATCH (p)-[m:manager]->(who), (p)-[u:uses]->(s) WHERE overlaps(m, u) RETURN who, s`, []string{"Linus | PostgreSQL", "Ada | Oracle ?", "Ada | PostgreSQL ?"}},
		{`MATCH (p)-[u:uses]->(s) WHERE u.from >= "2020" RETURN s, p`, []string{"PostgreSQL | Boreal", "Go | Austral ?", "PostgreSQL | Zenith ?"}},
		{`MATCH (p)-[u:uses]->(s) WHERE u.to < "2020-02" RETURN s, p`, []string{"Oracle | Boreal", "Go | Austral ?", "PostgreSQL | Zenith ?"}},
		{`MATCH (c)-[a:answers]->(t) WHERE a.observed > "2020" RETURN t`, []string{"T2", "T3"}},
		{`MATCH (p)-[c:client]->({name: "Acme"}) WHERE c.observed = "2018" RETURN p`, []string{"Austral", "Boreal ?"}},

		// Values.
		{`MATCH (p:Project)-[:client]->(c) WHERE p.budget > 10000 RETURN p, p.budget`, []string{"Boreal | 12000"}},
		{`MATCH (p:Project)-[:client]->(c) WHERE p.budget <-4 RETURN p`, []string{"Austral"}},
		{`MATCH (p:Project)-[:client]->(c) RETURN p, p.budget, p.status ORDER BY p.budget DESC`, []string{"Boreal | 12000 | Active", "Austral | -5 | -", "Zenith | - | -"}},
		{`MATCH (p {status: "Active", public: true})-[:client]->(c) RETURN p`, []string{"Boreal"}},
		{`MATCH (p)-[:status]->(s) WHERE s CONTAINS "ACT" RETURN s`, []string{"Active"}},
		{`MATCH (p)-[:deadline]->(d) WHERE d <= "2023" RETURN d`, []string{"2023-06"}},
		{`MATCH (p)-[:deadline]->(d) WHERE d = "2023-06-15" RETURN d`, []string{"2023-06 ?"}},
		{`MATCH (p)-[:deadline]->(d) WHERE d <> "2024" AND p.public <> false RETURN d`, []string{"2023-06"}},

		// Names, wherever they are written.
		{`MATCH (p:Project)-[:uses]->(s) WHERE p.client = "Umbrella" RETURN s`, []string{"PostgreSQL"}},
		{`MATCH (p:Project)-[:uses]->(s) WHERE s = "postgres" RETURN p`, []string{"Boreal", "Zenith"}},
		{`MATCH (p:Project)-[:uses]->(s) WHERE s.name <> "Postgres" RETURN s`, []string{"Go", "Oracle"}},
		{`MATCH (p:Project)-[:uses]->(s) WHERE s.name CONTAINS "gres" AND p.id = "zenith" RETURN s.id`, []string{"postgresql"}},
		{`MATCH (p:Project)-[:uses]->({name: "Unheard of"}) RETURN p`, []string{}},
	} {
		q, err := query.Parse(tc.text)
		if err != nil {
			t.Errorf("%s: unexpected error: %v", tc.text, err)
			continue
		}
		result, err := query.Run(context.Background(), s.schema, s.facts, q)
		if err != nil {
			t.Errorf("%s: unexpected error: %v", tc.text, err)
			continue
		}
		if got := render(result); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n  expected %q\n  got      %q", tc.text, tc.want, got)
		}
	}
}

func TestResult(t *testing.T) {
	s := corpus(t)

	// The Go form of a query.
	result, err := query.Run(context.Background(), s.schema, s.facts, query.Query{
		Match: []query.Pattern{{
			Subject:   query.Node{Var: "p", Type: "Project"},
			Relations: []string{"client"},
			Object:    query.Node{Var: "c"},
		}},
		Where:   []query.Condition{query.Compare{Field: query.Field{Var: "c", Name: "id"}, Op: query.Equal, Value: ontology.Text("acme")}},
		Return:  []query.Column{{Field: query.Field{Var: "p"}}, {Field: query.Field{Var: "c", Name: "name"}, Alias: "company"}},
		OrderBy: []query.Order{{Field: query.Field{Var: "p"}, Desc: true}},
		Limit:   1,
	})
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	if !slices.Equal(result.Columns, []string{"p", "company"}) || result.Total != 2 {
		t.Errorf("unexpected result: %+v", result)
	}
	if got := render(result); !slices.Equal(got, []string{"Boreal | Acme"}) {
		t.Fatalf("unexpected rows: %q", got)
	}

	// Both documents stating the row are given.
	var sources []string
	for _, evidence := range result.Rows[0].Evidence {
		sources = append(sources, evidence.Source.Path)
	}
	if !slices.Equal(sources, []string{"/1.md", "/25.md"}) {
		t.Errorf("unexpected evidence: %q", sources)
	}
}

func TestErrors(t *testing.T) {
	s := corpus(t)

	for _, tc := range []struct {
		text string
		is   error
		want string
	}{
		{``, query.ErrSyntax, "character 1: expected MATCH, got the end"},
		{`MATCH (p) RETURN p`, query.ErrSyntax, "expected a relation"},
		{`MATCH (p)-[:uses]-(s) RETURN p`, query.ErrSyntax, "a relation has a direction"},
		{`MATCH (p)-[:uses*2]->(s) RETURN p`, query.ErrSyntax, "variable-length"},
		{`MATCH (p)-[:uses]->(s) WHERE p.budget > 1 OR p.budget < 0 RETURN p`, query.ErrSyntax, "OR is not supported"},
		{`MATCH (p)-[:uses]->(s) WHERE NOT p.budget > 1 RETURN p`, query.ErrSyntax, "NOT is not supported"},
		{`MATCH (p)-[:uses]->(s) RETURN count(p)`, query.ErrSyntax, `"count" is not supported`},
		{`MATCH (p)-[:uses]->({name: "x) RETURN p`, query.ErrSyntax, "character 28: unterminated text"},
		{`MATCH (é)-[:uses]->(s) RETURN é !`, query.ErrSyntax, "character 33: unexpected '!'"},
		{`MATCH (p)-[u:uses]->(s) WHERE at(u, "May") RETURN p`, query.ErrSyntax, "expected YYYY"},
		{`MATCH (p)-[:uses]->(s) RETURN p LIMIT 0`, query.ErrSyntax, "positive number"},
		{`MATCH (p)-[:uses]->(s) DELETE p`, query.ErrSyntax, "expected RETURN"},

		{`MATCH (p)-[:owns]->(s) RETURN p`, query.ErrInvalidQuery, `unknown relation "owns" (known: client, uses`},
		{`MATCH (p:Planet)-[:uses]->(s) RETURN p`, query.ErrInvalidQuery, `unknown type "Planet" (known: Project`},
		{`MATCH (s:Software)-[:uses]->(p) RETURN p`, query.ErrInvalidQuery, "goes from Project to Software"},
		{`MATCH (p)-[:budget]->({name: "x"}) RETURN p`, query.ErrInvalidQuery, "goes from Project to a number"},
		{`MATCH (p:Project)-[:uses]->(s) RETURN p.color`, query.ErrInvalidQuery, "no field \"color\" (known: name, id, type, client, uses"},
		{`MATCH (p)-[:uses]->(s) RETURN x`, query.ErrInvalidQuery, `unknown variable "x"`},
		{`MATCH (p)-[r:uses]->(s) RETURN r`, query.ErrInvalidQuery, "from, to, observed and relation"},
		{`MATCH (p)-[r:uses]->(s) WHERE at(p, "2020") RETURN p`, query.ErrInvalidQuery, "not the variable of a fact"},
		{`MATCH (p)-[r:uses]->(s) WHERE during(r, "2020", "2019") RETURN p`, query.ErrInvalidQuery, "2020 is after 2019"},
		{`MATCH (p)-[r:uses]->(s) WHERE p.budget > "a lot" RETURN p`, query.ErrInvalidQuery, "expected a number"},
		{`MATCH (p)-[r:uses]->(s) WHERE r.from > "May" RETURN p`, query.ErrInvalidQuery, "invalid date"},
		{`MATCH (p)-[r:uses]->(s) WHERE p.budget = s RETURN p`, query.ErrInvalidQuery, "can be compared"},
		{`MATCH (p)-[:budget]->(b) RETURN b.name`, query.ErrInvalidQuery, "only entities have fields"},
		{`MATCH (p)-[r:uses]->(r) RETURN p`, query.ErrInvalidQuery, "used twice"},
		{`MATCH (c)-[:country]->({name: "Spain"}) RETURN c`, ontology.ErrUnknownEntity, "Spain"},
	} {
		q, err := query.Parse(tc.text)
		if err == nil {
			_, err = query.Run(context.Background(), s.schema, s.facts, q)
		}
		if !errors.Is(err, tc.is) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s:\n  expected %q\n  got      %v", tc.text, tc.want, err)
		}
	}
}

func TestTooManyRows(t *testing.T) {
	s := &stated{t: t, schema: newSchema(t)}
	for i := range 400 {
		s.add(fmt.Sprintf("P%d", i), "uses", "Go", ontology.Period{}, ontology.Date{})
	}

	q, err := query.Parse(`MATCH (a)-[:uses]->(x), (b)-[:uses]->(y) RETURN a, b`)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	if _, err := query.Run(context.Background(), s.schema, s.facts, q); !errors.Is(err, query.ErrTooManyRows) {
		t.Errorf("expected ErrTooManyRows, got %v", err)
	}
}

// TestRunReadsEnough compares, on random facts, the answers of a query with
// those obtained by trying every combination of all the facts: reading only a
// selection of them must not change a row nor its certainty.
func TestRunReadsEnough(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	pick := func(names ...string) string { return names[random.IntN(len(names))] }

	nonEmpty := 0

	for range 400 {
		s := &stated{t: t, schema: newSchema(t)}
		for range 14 {
			from := ontology.Year(2010 + random.IntN(6))
			valid := []ontology.Period{{}, {From: from}, ontology.Since(from), ontology.Until(from), ontology.Between(from, ontology.Year(2016))}[random.IntN(5)]
			observed := []ontology.Date{{}, ontology.Year(2010 + random.IntN(8))}[random.IntN(2)]
			if random.IntN(2) == 0 {
				s.add(pick("A", "B"), "manager", pick("X", "Y", "Z"), valid, observed)
			} else {
				s.add(pick("X", "Y", "Z"), "works_on", pick("A", "B"), valid, observed)
			}
		}

		at := ontology.Year(2010 + random.IntN(8))
		object := pick("X", "Y")

		q := query.Query{
			Match: []query.Pattern{
				{Fact: "m", Subject: query.Node{Var: "p"}, Relations: []string{"manager"}, Object: query.Node{Var: "who", Name: object}},
				{Fact: "w", Subject: query.Node{Var: "other"}, Relations: []string{"works_on"}, Object: query.Node{Var: "p"}},
			},
			Where:  []query.Condition{query.During{Fact: "m", From: at, To: at}, query.Overlaps{Fact: "m", Other: "w"}},
			Return: []query.Column{{Field: query.Field{Var: "p"}}, {Field: query.Field{Var: "other"}}},
		}
		result, err := query.Run(context.Background(), s.schema, s.facts, q)
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}

		expected := map[string]ontology.Certainty{}
		timeline := s.schema.Timeline(s.facts)
		for _, m := range timeline {
			for _, w := range timeline {
				if m.Relation != "manager" || w.Relation != "works_on" || !ontology.SameValue(m.Subject, w.Object) || m.Object.String() != object {
					continue
				}
				if c := min(m.When.At(at), m.When.Overlaps(w.When)); c != ontology.No {
					key := m.Subject.String() + " | " + w.Subject.String()
					expected[key] = max(expected[key], c)
				}
			}
		}

		got := map[string]ontology.Certainty{}
		for _, r := range result.Rows {
			got[r.Values[0].String()+" | "+r.Values[1].String()] = r.Certainty
		}
		if fmt.Sprint(got) != fmt.Sprint(expected) {
			t.Fatalf("expected %v, got %v for %+v", expected, got, s.facts)
		}
		if len(got) > 0 {
			nonEmpty++
		}
	}

	if nonEmpty < 100 {
		t.Errorf("only %d queries had an answer", nonEmpty)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(`MATCH (p:Project {name: "x", budget: -3})-[r:uses|client]->(s)<--(q) WHERE at(r, date()) AND p.x <-5 RETURN p AS y ORDER BY y DESC LIMIT 3;`)
	f.Add(`MATCH (a)-[r]->(b) WHERE since(r, r) AND during(r, null, "2020") RETURN type(r)`)

	f.Fuzz(func(t *testing.T, text string) {
		if _, err := query.Parse(text); err != nil && !errors.Is(err, query.ErrSyntax) {
			t.Errorf("unexpected error: %+v", err)
		}
	})
}

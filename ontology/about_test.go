package ontology_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

// memoryReader selects facts as a store does.
type memoryReader []ontology.Fact

func (r memoryReader) ListFacts(_ context.Context, s ontology.Selection) ([]ontology.Fact, error) {
	var selected []ontology.Fact
	for _, fact := range r {
		object, _ := fact.Object.(ontology.EntityRef)
		if (len(s.Relations) == 0 || slices.Contains(s.Relations, fact.Relation)) &&
			(len(s.Subjects) == 0 || slices.Contains(s.Subjects, fact.Subject.ID)) &&
			(len(s.Objects) == 0 || slices.Contains(s.Objects, object.ID)) {
			selected = append(selected, fact)
		}
	}
	return selected, nil
}

func TestAbout(t *testing.T) {
	ctx := context.Background()

	schema, err := ontology.NewSchema(
		ontology.Type("Project"),
		ontology.Type("Topic"),
		ontology.Type("Client", ontology.WithEntities(ontology.Entity{ID: "c-1", Label: "Acme Corporation", Aliases: []string{"Acme"}})),
		ontology.Type("Tool"),
		ontology.Type("Person"),
		ontology.Relation("client", "Project", "Client"),
		ontology.Relation("uses", "Project", "Tool"),
		ontology.Relation("topic", "Project", "Topic"),
		ontology.Relation("follows", "Project", "Project"),
		ontology.Relation("manager", "Project", "Person", ontology.SingleValued()),
		ontology.Attribute("budget", "Project", ontology.KindNumber),
	)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	var facts memoryReader
	state := func(doc, subject, relation, object, since, observed string) {
		t.Helper()
		def, _ := schema.Relation(relation)
		fact := ontology.Fact{Relation: relation, Evidence: ontology.Evidence{Source: &url.URL{Scheme: "file", Path: "/" + doc}}}
		if fact.Subject, err = schema.Resolve(ctx, def.From, subject); err != nil {
			t.Fatalf("%+v", err)
		}
		if def.Kind == ontology.KindNumber {
			fact.Object = ontology.Number(len(object))
		} else if fact.Object, err = schema.Resolve(ctx, def.To, object); err != nil {
			t.Fatalf("%+v", err)
		}
		for text, date := range map[string]*ontology.Date{since: &fact.Valid.From, observed: &fact.ObservedAt} {
			if text != "" {
				if *date, err = ontology.ParseDate(text); err != nil {
					t.Fatalf("%+v", err)
				}
			}
		}
		facts = append(facts, fact)
	}

	state("a", "Boreal", "client", "Acme", "", "2018")
	state("b", "Boreal", "client", "ACME CORPORATION", "", "2020")
	state("a", "Boreal", "uses", "PostgreSQL", "", "")
	state("a", "Boreal", "budget", "xxx", "", "")
	state("a", "Boreal", "manager", "Ada Martin", "2018", "")
	state("b", "Boreal", "manager", "Linus", "2021", "")
	state("c", "Austral", "client", "Acme", "", "2022")
	state("c", "Austral", "uses", "C++", "", "")
	state("c", "Austral", "uses", "IT", "", "")
	state("c", "Austral", "uses", "Go", "", "")
	state("c", "Austral", "uses", "Go Fish", "", "")
	state("c", "Austral", "topic", "Go", "", "")
	state("c", "Austral", "topic", "2024", "", "")
	state("d", "Zenith", "uses", "PostgreSQL", "", "2023")
	state("d", "Zenith", "follows", "Zenith", "", "")

	isCommon := func(word string) bool { return slices.Contains([]string{"it", "the", "a"}, word) }

	for text, want := range map[string]string{
		// The alias is known, the fact leading to both comes first, and what two
		// documents state is given once.
		"Which projects of ACME use postgresql?": "ACME: Boreal client Acme Corporation (2), Austral client Acme Corporation (1)" +
			" | postgresql: Boreal uses PostgreSQL (1), Zenith uses PostgreSQL (1)",
		// Accents, punctuation and elisions.
		"l'été d'Àda-Martin": "Àda-Martin: Boreal manager Ada Martin (1)",
		// The longest name wins, and a name may designate several entities.
		"go fish":  "go fish: Austral uses Go Fish (1)",
		"go, fish": "go, fish: Austral uses Go Fish (1)",
		"with go":  "go: Austral uses Go (1) | go: Austral topic Go (1)",
		"C++ or C": "C++: Austral uses C++ (1)",
		// A pronoun is not a department, and a year names nothing.
		"is it the best?":     "",
		"the best IT, a 2024": "IT: Austral uses IT (1)",
		// A fact of an entity about itself is given once.
		"zenith":  "zenith: Zenith uses PostgreSQL (1), Zenith follows Zenith (1)",
		"acmes ?": "",
		"":        "",
		"« ? »":   "",
	} {
		about, err := ontology.About(ctx, schema, facts, text, ontology.AboutOptions{IsCommon: isCommon})
		if err != nil {
			t.Fatalf("%q: %+v", text, err)
		}
		var got []string
		for _, e := range about {
			var stated []string
			for _, fact := range e.Facts {
				stated = append(stated, fmt.Sprintf("%s %s %s (%d)", fact.Subject, fact.Relation, fact.Object, len(fact.Evidences)))
			}
			if e.Total != len(e.Facts) {
				t.Errorf("%q: total %d for %d facts", text, e.Total, len(e.Facts))
			}
			got = append(got, e.Mention+": "+strings.Join(stated, ", "))
		}
		if got := strings.Join(got, " | "); got != want {
			t.Errorf("%q: expected\n%s\ngot\n%s", text, want, got)
		}
	}

	// Another manager ends the first one, even when only the first is named.
	about, err := ontology.About(ctx, schema, facts, "Ada Martin", ontology.AboutOptions{})
	if err != nil || len(about) != 1 {
		t.Fatalf("unexpected answer: %+v, %+v", about, err)
	}
	if held := about[0].Facts[0].When.At(ontology.Year(2022)); held != ontology.No {
		t.Errorf("expected the first manager to be replaced in 2022, got %s", held)
	}

	// The most recent statement is the one kept.
	about, err = ontology.About(ctx, schema, facts, "Boreal", ontology.AboutOptions{Limit: 1})
	if err != nil || len(about) != 1 || len(about[0].Facts) != 1 || about[0].Total != 5 {
		t.Fatalf("unexpected answer: %+v, %+v", about, err)
	}
	if fact := about[0].Facts[0]; fact.Relation != "manager" || fact.Object.String() != "Linus" {
		t.Errorf("expected the latest fact, got %+v", fact)
	}
	about, _ = ontology.About(ctx, schema, facts, "Acme", ontology.AboutOptions{})
	if fact := about[0].Facts[1]; fact.ObservedAt.String() != "2020" || fact.Evidences[0].Source.Path != "/b" {
		t.Errorf("expected the statement of 2020, got %+v", fact)
	}

	// A question as long as a document is read in part, and does not fail.
	about, err = ontology.About(ctx, schema, facts, strings.Repeat("Acme and more ", 10_000)+"Boreal", ontology.AboutOptions{})
	if err != nil || len(about) != 1 || about[0].Mention != "Acme" {
		t.Errorf("unexpected answer: %+v, %+v", about, err)
	}
}

// TestAboutResolverCalls checks that the resolvers are not asked for the words
// that cannot name anything, and that their answers are checked.
func TestAboutResolverCalls(t *testing.T) {
	about := func(answer ontology.EntityRef) (asked []string, err error) {
		schema, err := ontology.NewSchema(ontology.Type("Team"), ontology.Type("Person", ontology.WithResolver(ontology.ResolverFunc(
			func(_ context.Context, mention string) (ontology.EntityRef, bool, error) {
				asked = append(asked, mention)
				return answer, true, nil
			},
		))))
		if err != nil {
			t.Fatalf("%+v", err)
		}
		_, err = ontology.About(context.Background(), schema, memoryReader{}, "Who is it, in 2024 IT", ontology.AboutOptions{
			IsCommon: func(word string) bool { return slices.Contains([]string{"who", "is", "it", "in"}, word) },
		})
		return asked, err
	}

	asked, err := about(ontology.EntityRef{ID: "ada"})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	for _, mention := range asked {
		if strings.ToLower(mention) == mention {
			t.Errorf("a resolver was asked for %q", mention)
		}
	}
	if !slices.Contains(asked, "IT") || !slices.Contains(asked, "Who is") {
		t.Errorf("a name was not asked for: %q", asked)
	}

	for _, invalid := range []ontology.EntityRef{{}, {Type: "Team", ID: "core"}} {
		if _, err := about(invalid); err == nil {
			t.Errorf("expected the answer %+v to be refused", invalid)
		}
	}
}

func TestAboutResolverFailure(t *testing.T) {
	failure := errors.New("directory unreachable")
	schema, err := ontology.NewSchema(ontology.Type("Person", ontology.WithResolver(ontology.ResolverFunc(
		func(context.Context, string) (ontology.EntityRef, bool, error) {
			return ontology.EntityRef{}, false, failure
		},
	))))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if _, err := ontology.About(context.Background(), schema, memoryReader{}, "Ada", ontology.AboutOptions{}); !errors.Is(err, failure) {
		t.Errorf("expected the error of the resolver, got %v", err)
	}
}

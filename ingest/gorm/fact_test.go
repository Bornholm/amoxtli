package gorm

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

func TestFacts(t *testing.T) {
	ctx := context.Background()

	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "facts.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testFacts(t, ctx, store)
}

// Finding the facts of an entity must not read every fact of the relation.
func TestFactsIndexes(t *testing.T) {
	ctx := context.Background()

	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "facts.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	if _, err := store.ListFacts(ctx, ontology.Selection{}); err != nil {
		t.Fatalf("%+v", err)
	}

	for want, selection := range map[string]ontology.Selection{
		"(relation=? AND subject_id=?)": {Relations: []string{"r"}, Subjects: []string{"x"}},
		"(relation=? AND object_id=?)":  {Relations: []string{"r"}, Objects: []string{"x"}},
	} {
		query := selectFacts(store.DB().Session(&gorm.Session{DryRun: true}), selection).Scan(&[]factRow{}).Statement

		var plan []struct{ Detail string }
		if err := store.DB().Raw("EXPLAIN QUERY PLAN "+query.SQL.String(), query.Vars...).Scan(&plan).Error; err != nil {
			t.Fatalf("%+v", err)
		}
		if !strings.Contains(fmt.Sprint(plan), want) {
			t.Errorf("expected %s in the plan of\n%s\ngot %v", want, query.SQL.String(), plan)
		}
	}
}

func TestFactsPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping: requires docker + postgres")
	}
	if os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}

	ctx := context.Background()

	store, err := NewPostgresStore(ctx, startPostgresContainer(t, ctx))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testFacts(t, ctx, store)
}

func TestFormerFacts(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "facts.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testFormerFacts(t, context.Background(), store)
}

func TestFormerFactsPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping: requires docker + postgres")
	}
	if os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}

	ctx := context.Background()

	store, err := NewPostgresStore(ctx, startPostgresContainer(t, ctx))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testFormerFacts(t, ctx, store)
}

func testFacts(t *testing.T, ctx context.Context, store *Store) {
	coll, err := store.CreateCollection(ctx, "first")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	other, err := store.CreateCollection(ctx, "second")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	idA := saveDocument(t, ctx, store, coll, "mem:///a", "# A\n")
	saveDocument(t, ctx, store, other, "mem:///b", "# B\n")
	sourceA, sourceB := &url.URL{Scheme: "mem", Path: "/a"}, &url.URL{Scheme: "mem", Path: "/b"}

	ref := func(typeName, id string) ontology.EntityRef {
		return ontology.EntityRef{Type: typeName, ID: id, Label: "Label of " + id}
	}
	fact := func(source *url.URL, subject, relation string, object ontology.Value) ontology.Fact {
		return ontology.Fact{Subject: ref("T", subject), Relation: relation, Object: object, Evidence: ontology.Evidence{Source: source}}
	}

	dated := fact(sourceA, "x", "r", ref("U", "y"))
	dated.Valid = ontology.Since(ontology.Month(2014, 9))
	dated.ObservedAt = ontology.Instant(time.Date(2024, 5, 6, 7, 8, 9, 123456789, time.UTC))
	dated.Evidence.Section, dated.Evidence.Start, dated.Evidence.End = "section", 12, 34
	ended := fact(sourceA, "x", "r", ref("U", "z"))
	ended.Valid = ontology.Between(ontology.Year(2010), ontology.Day(2011, 2, 3))

	// The same identifiers with another type or another label.
	unnamed := fact(sourceA, "x", "r", ontology.EntityRef{Type: "U", ID: "u"})
	unnamed.Subject = ontology.EntityRef{Type: "V", ID: "x", Label: "x"}
	renamed := fact(sourceA, "x", "same", ontology.EntityRef{Type: "V", ID: "u", Label: "u"})
	renamed.Subject = ontology.EntityRef{Type: "V", ID: "x", Label: "Label of x"}

	factsA := []ontology.Fact{
		dated,
		ended,
		fact(sourceA, "x", "text", ontology.Text("été \"quoted\"\nline")),
		fact(sourceA, "x", "text", ontology.Text("")),
		fact(sourceA, "x", "number", ontology.Number(-1234567.125)),
		fact(sourceA, "x", "bool", ontology.Bool(true)),
		fact(sourceA, "x", "bool", ontology.Bool(false)),
		fact(sourceA, "x", "date", ontology.Year(2020)),
		unnamed,
		renamed,
	}
	factsB := []ontology.Fact{fact(sourceB, "w", "r", ref("U", "y"))}

	save := func(source *url.URL, facts []ontology.Fact) {
		t.Helper()
		if err := store.SaveFacts(ctx, source, facts); err != nil {
			t.Fatalf("%+v", err)
		}
	}
	expect := func(name string, selection ontology.Selection, want ...ontology.Fact) {
		t.Helper()
		got, err := store.ListFacts(ctx, selection)
		if err != nil {
			t.Fatalf("%s: %+v", name, err)
		}
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("%s: expected\n%+v\ngot\n%+v", name, want, got)
		}
	}

	save(sourceA, factsA)
	save(sourceB, factsB)
	// Saving again replaces.
	save(sourceB, factsB)

	expect("all", ontology.Selection{}, append(append([]ontology.Fact{}, factsA...), factsB...)...)
	expect("relation", ontology.Selection{Relations: []string{"r"}}, dated, ended, unnamed, factsB[0])
	expect("subject", ontology.Selection{Relations: []string{"r"}, Subjects: []string{"x", "unknown"}}, dated, ended, unnamed)
	expect("object", ontology.Selection{Relations: []string{"r"}, Objects: []string{"y"}}, dated, factsB[0])
	expect("order", ontology.Selection{Relations: []string{"date", "same", "r"}}, dated, ended, factsA[7], unnamed, renamed, factsB[0])
	expect("both", ontology.Selection{Subjects: []string{"x"}, Objects: []string{"y", "u"}}, dated, unnamed, renamed)
	expect("collection", ontology.Selection{Collections: []model.CollectionID{other.ID()}}, factsB[0])

	// A name is kept once per document, here x thrice, y, z and u twice, then w and y.
	expectRows(t, store, &FactEntity{}, 7+2)

	// More entities than an insertion holds, each found back.
	named := make([]ontology.Fact, 2*factsBatchSize+1)
	for i := range named {
		named[i] = fact(sourceB, "w", "many", ref("U", strconv.Itoa(i)))
	}
	save(sourceB, named)
	expect("many entities", ontology.Selection{Relations: []string{"many"}}, named...)

	// More facts than an insertion holds, with what PostgreSQL refuses.
	many := make([]ontology.Fact, 2*factsBatchSize+1)
	for i := range many {
		many[i] = fact(sourceB, "w", "text", ontology.Text("a\x00b\xff"))
	}
	save(sourceB, many)
	got, err := store.ListFacts(ctx, ontology.Selection{Subjects: []string{"w"}})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	expectRows(t, store, &FactEntity{}, 7+1)
	if len(got) != len(many) || got[0].Object != ontology.Text("ab\uFFFD") {
		t.Errorf("unexpected facts: %d, first %+v", len(got), got[0])
	}

	if err := store.SaveFacts(ctx, &url.URL{Scheme: "mem", Path: "/missing"}, factsA); !errors.Is(err, ingest.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}

	// Facts disappear with their document, however it does.
	saveDocument(t, ctx, store, other, "mem:///b", "# B again\n")
	expect("replaced", ontology.Selection{Subjects: []string{"w"}})

	save(sourceB, factsB)
	if err := store.DeleteDocumentBySource(ctx, sourceB); err != nil {
		t.Fatalf("%+v", err)
	}
	expect("deleted by source", ontology.Selection{Subjects: []string{"w"}})

	if err := store.DeleteDocumentByID(ctx, idA); err != nil {
		t.Fatalf("%+v", err)
	}

	// Not only hidden by the missing document.
	expectRows(t, store, &DocumentFact{}, 0)
	expectRows(t, store, &FactEntity{}, 0)
}

func expectRows(t *testing.T, store *Store, table any, want int64) {
	t.Helper()

	var got int64
	if err := store.DB().Model(table).Count(&got).Error; err != nil || got != want {
		t.Errorf("%T: expected %d rows, got %d (%v)", table, want, got, err)
	}
}

func testFormerFacts(t *testing.T, ctx context.Context, store *Store) {
	// Before the first use, which migrates.
	if err := store.DB().Exec("CREATE TABLE document_facts (id integer PRIMARY KEY, document_id text NOT NULL, subject_id text NOT NULL, subject_label text)").Error; err != nil {
		t.Fatalf("%+v", err)
	}
	if err := store.DB().Exec("INSERT INTO document_facts VALUES (1, 'd', 's', 'S')").Error; err != nil {
		t.Fatalf("%+v", err)
	}

	source := &url.URL{Scheme: "mem", Path: "/a"}
	coll, err := store.CreateCollection(ctx, "first")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	saveDocument(t, ctx, store, coll, source.String(), "# A\n")

	facts := []ontology.Fact{{
		Subject: ontology.EntityRef{Type: "T", ID: "x", Label: "X"}, Relation: "r", Object: ontology.Text("y"),
		Evidence: ontology.Evidence{Source: source},
	}}
	if err := store.SaveFacts(ctx, source, facts); err != nil {
		t.Fatalf("%+v", err)
	}
	if got, err := store.ListFacts(ctx, ontology.Selection{}); err != nil || !reflect.DeepEqual(got, facts) {
		t.Errorf("unexpected facts: %+v (%v)", got, err)
	}

	// Only once: the facts of the current layout stay.
	if err := dropFormerFacts(store.DB()); err != nil {
		t.Fatalf("%+v", err)
	}
	expectRows(t, store, &DocumentFact{}, 1)
}

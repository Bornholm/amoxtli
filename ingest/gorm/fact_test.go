package gorm

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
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

	factsA := []ontology.Fact{
		dated,
		ended,
		fact(sourceA, "x", "text", ontology.Text("été \"quoted\"\nline")),
		fact(sourceA, "x", "text", ontology.Text("")),
		fact(sourceA, "x", "number", ontology.Number(-1234567.125)),
		fact(sourceA, "x", "bool", ontology.Bool(true)),
		fact(sourceA, "x", "bool", ontology.Bool(false)),
		fact(sourceA, "x", "date", ontology.Year(2020)),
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
	expect("relation", ontology.Selection{Relations: []string{"r"}}, dated, ended, factsB[0])
	expect("subject", ontology.Selection{Relations: []string{"r"}, Subjects: []string{"x", "unknown"}}, dated, ended)
	expect("object", ontology.Selection{Relations: []string{"r"}, Objects: []string{"y"}}, dated, factsB[0])
	expect("collection", ontology.Selection{Collections: []model.CollectionID{other.ID()}}, factsB[0])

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
	var left int64
	if err := store.DB().Model(&DocumentFact{}).Count(&left).Error; err != nil || left != 0 {
		t.Errorf("%d facts left without a document (%v)", left, err)
	}
}

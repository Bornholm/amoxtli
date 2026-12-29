package amoxtli_test

import (
	"bytes"
	"context"
	"io"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/amoxtli"
	"github.com/bornholm/amoxtli/index"
	bleveIndex "github.com/bornholm/amoxtli/index/bleve"
	gormStore "github.com/bornholm/amoxtli/ingest/gorm"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/extract"
	"github.com/bornholm/amoxtli/ontology/query"
	"github.com/bornholm/amoxtli/task"
	"github.com/pkg/errors"
)

func newFactsSchema(t *testing.T, funcs ...ontology.TypeOption) *ontology.Schema {
	t.Helper()

	schema, err := ontology.NewSchema(
		ontology.Type("Project"),
		ontology.Type("Person", funcs...),
		ontology.Type("Software"),
		ontology.Relation("manager", "Project", "Person", ontology.SingleValued()),
		ontology.Relation("uses", "Project", "Software"),
		ontology.Attribute("start", "Project", ontology.KindDate),
	)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return schema
}

var factsRules = extract.Rules{{
	Name:    "sheet",
	Subject: extract.Entity("Project", extract.Heading(1)),
	Facts: []extract.FactRule{
		{Relation: "uses", Values: extract.ListUnder("Tools")},
		{Relation: "manager", Values: extract.Metadata("manager"), From: extract.Metadata("since")},
		{Relation: "start", Values: extract.Metadata("start")},
	},
	ObservedAt: extract.Metadata("date"),
}}

type factsCodex struct {
	*amoxtli.Codex
	store      *gormStore.Store
	collection model.CollectionID
}

func newFactsCodex(t *testing.T, schema *ontology.Schema, extractors ...ontology.Extractor) *factsCodex {
	t.Helper()

	ctx := context.Background()
	dir := t.TempDir()

	store, err := gormStore.NewSQLiteStore(filepath.Join(dir, "store.sqlite"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	idx, err := bleveIndex.OpenOrCreate(ctx, filepath.Join(dir, "index.bleve"))
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	opts := []amoxtli.Option{
		amoxtli.WithStore(store),
		amoxtli.WithIndexers(amoxtli.Indexer{ID: "bleve", Index: idx, Weight: 1}),
	}
	if schema != nil {
		opts = append(opts, amoxtli.WithOntology(schema, extractors...))
	}

	codex, err := amoxtli.New(ctx, opts...)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	t.Cleanup(func() { _ = codex.Close() })

	collection, err := codex.CreateCollection(ctx, "facts")
	if err != nil {
		t.Fatalf("%+v", err)
	}

	return &factsCodex{Codex: codex, store: store, collection: collection}
}

func (c *factsCodex) index(t *testing.T, path, content string, funcs ...amoxtli.IndexFileOption) error {
	t.Helper()
	source := &url.URL{Scheme: "file", Path: path}
	return c.IndexFileSync(context.Background(), c.collection, "doc.md", strings.NewReader(content), append(funcs, amoxtli.WithIndexFileSource(source))...)
}

func (c *factsCodex) ask(t *testing.T, opts amoxtli.FactOptions, text string) []string {
	t.Helper()

	q, err := query.Parse(text)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	result, err := c.QueryFacts(context.Background(), q, opts)
	if err != nil {
		t.Fatalf("%+v", err)
	}

	answers := []string{}
	for _, row := range result.Rows {
		answer := row.Values[0].String()
		if row.Certainty != ontology.Certain {
			answer += "?"
		}
		answers = append(answers, answer)
	}

	return answers
}

const borealSheet = "---\nmanager: Ada\nsince: 2019\ndate: 2020-01-01\n---\n\n# Boreal\n\nIntro.\n\n## Technical\n\n### Tools\n\n- Go\n- PostgreSQL\n"

func TestFactsFollowDocuments(t *testing.T) {
	ctx := context.Background()
	codex := newFactsCodex(t, newFactsSchema(t), factsRules)

	const tools = `MATCH (p)-[:uses]->(s) RETURN s`
	const manager = `MATCH (p)-[m:manager]->(who) WHERE at(m, "2020-01-01") RETURN who`

	expect := func(when, text string, want ...string) {
		t.Helper()
		if got := codex.ask(t, amoxtli.FactOptions{}, text); !slices.Equal(got, want) {
			t.Errorf("%s: expected %q, got %q", when, want, got)
		}
	}

	if err := codex.index(t, "/boreal.md", borealSheet, amoxtli.WithIndexFileMetadata(map[string]any{
		"start": time.Date(2018, 3, 4, 10, 0, 0, 0, time.FixedZone("", 7200)),
	})); err != nil {
		t.Fatalf("%+v", err)
	}
	expect("indexed", tools, "Go", "PostgreSQL")
	expect("indexed", `MATCH (p)-[:start]->(d) RETURN d`, "2018-03-04T08:00:00Z")

	// Everything about the facts, evidence included, is the same whether they
	// are read from a file or from the stored document.
	before, err := codex.store.ListFacts(ctx, ontology.Selection{})
	if err != nil {
		t.Fatalf("%+v", err)
	}

	report, err := codex.RebuildFacts(ctx)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if report.Documents != 1 || report.Facts != len(before) || len(before) != 4 {
		t.Errorf("unexpected report %+v for %d facts", report, len(before))
	}

	after, err := codex.store.ListFacts(ctx, ontology.Selection{})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("rebuilding changed the facts:\n%+v\n%+v", before, after)
	}

	taskID, err := codex.Reindex(ctx)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	for {
		state, err := codex.TaskState(ctx, taskID)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if state.Status == task.StatusSucceeded {
			break
		}
		if state.Status == task.StatusFailed {
			t.Fatalf("%+v", state.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if after, err = codex.store.ListFacts(ctx, ontology.Selection{}); err != nil || !reflect.DeepEqual(before, after) {
		t.Errorf("reindexing changed the facts:\n%+v\n%+v (%v)", before, after, err)
	}

	// The section of a fact can be read.
	sections, err := codex.GetSectionsByIDs(ctx, []model.SectionID{before[0].Evidence.Section})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	section := sections[before[0].Evidence.Section]
	if section == nil {
		t.Fatalf("unknown section %q", before[0].Evidence.Section)
	}
	if content, err := section.Content(); err != nil || !strings.Contains(string(content), "- Go") {
		t.Errorf("unexpected section %q, %v", content, err)
	}

	// A snapshot brings the facts back.
	backup, err := codex.Backup(ctx)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	snapshot, err := io.ReadAll(backup)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	restored := newFactsCodex(t, newFactsSchema(t), factsRules)
	if err := restored.Restore(ctx, bytes.NewReader(snapshot)); err != nil {
		t.Fatalf("%+v", err)
	}
	if got := restored.ask(t, amoxtli.FactOptions{}, tools); !slices.Equal(got, []string{"Go", "PostgreSQL"}) {
		t.Errorf("restored: got %q", got)
	}

	// New metadata, new facts.
	document, err := codex.GetDocumentBySource(ctx, &url.URL{Scheme: "file", Path: "/boreal.md"})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	expect("before the update", manager, "Ada?")
	if err := codex.UpdateDocumentMetadata(ctx, document.ID(), map[string]any{"manager": "Linus", "date": "2020-01-01"}); err != nil {
		t.Fatalf("%+v", err)
	}
	expect("after the update", manager, "Linus")

	// A new version replaces the facts of the previous one.
	if err := codex.index(t, "/boreal.md", "# Boreal\n\n## Tools\n\n- Rust\n"); err != nil {
		t.Fatalf("%+v", err)
	}
	expect("indexed again", tools, "Rust")
	expect("indexed again", manager)

	if err := codex.DeleteBySource(ctx, &url.URL{Scheme: "file", Path: "/boreal.md"}); err != nil {
		t.Fatalf("%+v", err)
	}
	expect("deleted", tools)
}

// TestFailedExtractionKeepsDocument checks that a directory that cannot be
// reached loses neither the document nor its facts.
func TestFailedExtractionKeepsDocument(t *testing.T) {
	ctx := context.Background()

	failure := errors.New("directory unreachable")
	failing := false
	codex := newFactsCodex(t, newFactsSchema(t, ontology.WithResolver(ontology.ResolverFunc(
		func(context.Context, string) (ontology.EntityRef, bool, error) {
			if failing {
				return ontology.EntityRef{}, false, failure
			}
			return ontology.EntityRef{}, false, nil
		},
	))), factsRules)

	if err := codex.index(t, "/boreal.md", borealSheet); err != nil {
		t.Fatalf("%+v", err)
	}

	failing = true
	if err := codex.index(t, "/boreal.md", strings.Replace(borealSheet, "Go", "Rust", 1)); !errors.Is(err, failure) {
		t.Fatalf("expected the error of the resolver, got %v", err)
	}

	if got := codex.ask(t, amoxtli.FactOptions{}, `MATCH (p)-[:uses]->(s) RETURN s`); !slices.Equal(got, []string{"Go", "PostgreSQL"}) {
		t.Errorf("expected the previous facts, got %q", got)
	}
	results, err := codex.Search(ctx, "PostgreSQL")
	if err != nil || len(results) != 1 {
		t.Errorf("expected the previous document to be found, got %v, %v", results, err)
	}
}

// TestFailedSaveKeepsDocument checks that facts that cannot be written lose
// neither the document nor the facts of its previous version.
func TestFailedSaveKeepsDocument(t *testing.T) {
	ctx := context.Background()
	codex := newFactsCodex(t, newFactsSchema(t), factsRules)

	if err := codex.index(t, "/boreal.md", borealSheet); err != nil {
		t.Fatalf("%+v", err)
	}

	if err := codex.store.DB().Exec(`CREATE TRIGGER refuse BEFORE INSERT ON document_facts BEGIN SELECT RAISE(ABORT, 'disk on fire'); END`).Error; err != nil {
		t.Fatalf("%+v", err)
	}
	if err := codex.index(t, "/boreal.md", strings.Replace(borealSheet, "Go", "Rust", 1)); err == nil || !strings.Contains(err.Error(), "disk on fire") {
		t.Fatalf("expected the error of the store, got %v", err)
	}

	if got := codex.ask(t, amoxtli.FactOptions{}, `MATCH (p)-[:uses]->(s) RETURN s`); !slices.Equal(got, []string{"Go", "PostgreSQL"}) {
		t.Errorf("expected the previous facts, got %q", got)
	}

	results, err := codex.Search(ctx, "PostgreSQL")
	if err != nil || len(results) != 1 {
		t.Fatalf("expected the previous document to be found, got %v, %v", results, err)
	}
	sections, err := codex.GetSectionsByIDs(ctx, results[0].Sections)
	if err != nil || len(sections) != len(results[0].Sections) {
		t.Errorf("expected the sections found to be readable, got %v, %v", sections, err)
	}
}

// TestFactsRestriction checks that a document a user cannot read shows neither
// in the rows, nor in the dates of the other facts, nor among the entities.
func TestFactsRestriction(t *testing.T) {
	ctx := context.Background()
	codex := newFactsCodex(t, newFactsSchema(t), factsRules)

	indexSheet := func(path, access, manager, since string) {
		t.Helper()
		content := "---\nmanager: " + manager + "\nsince: " + since + "\ndate: " + since + "\n---\n\n# Boreal\n"
		if err := codex.index(t, path, content, amoxtli.WithIndexFileMetadata(map[string]any{"_acl": []string{access}})); err != nil {
			t.Fatalf("%+v", err)
		}
	}
	indexSheet("/public.md", "everyone", "Ada", "2017")
	indexSheet("/secret.md", "board", "Linus", "2021")

	const managers = `MATCH (p)-[m:manager]->(who) WHERE at(m, "2022") RETURN who`
	restricted := amoxtli.FactOptions{Filter: index.Filter{index.Any("_acl", "everyone")}}

	if got := codex.ask(t, amoxtli.FactOptions{}, managers); !slices.Equal(got, []string{"Linus?"}) {
		t.Errorf("without a restriction: got %q", got)
	}
	// Ada's end is only known from the secret document.
	if got := codex.ask(t, restricted, managers); !slices.Equal(got, []string{"Ada?"}) {
		t.Errorf("with a filter: got %q", got)
	}

	entities, total, err := codex.Entities(ctx, amoxtli.EntityOptions{FactOptions: restricted, Type: "Person"})
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if total != 1 || entities[0].ID != "ada" || entities[0].Facts != 1 {
		t.Errorf("unexpected entities: %+v", entities)
	}
	if entities, total, err = codex.Entities(ctx, amoxtli.EntityOptions{Search: "BORÉ", Limit: 1}); err != nil || total != 1 || entities[0].Facts != 2 {
		t.Errorf("unexpected entities: %+v, %v", entities, err)
	}

	empty, err := codex.CreateCollection(ctx, "empty")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if got := codex.ask(t, amoxtli.FactOptions{Collections: []model.CollectionID{empty}}, managers); len(got) != 0 {
		t.Errorf("with an empty collection: got %q", got)
	}
	if got := codex.ask(t, amoxtli.FactOptions{Collections: []model.CollectionID{codex.collection}}, managers); len(got) != 1 {
		t.Errorf("with the collection of the documents: got %q", got)
	}

	// The same along with a search: that the first manager was replaced must
	// not show, not even through the date the fact ended.
	for name, tc := range map[string]struct {
		funcs []amoxtli.SearchOption
		want  ontology.Certainty
	}{
		"everything": {nil, ontology.No},
		"restricted": {[]amoxtli.SearchOption{amoxtli.WithSearchFilter(restricted.Filter...)}, ontology.Possible},
	} {
		page, err := codex.SearchPage(ctx, "What does Ada manage?", append(tc.funcs, amoxtli.WithSearchFacts(0))...)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if len(page.Facts) != 1 || len(page.Facts[0].Facts) != 1 {
			t.Fatalf("%s: unexpected facts: %+v", name, page.Facts)
		}
		if got := page.Facts[0].Facts[0].When.At(ontology.Year(2022)); got != tc.want {
			t.Errorf("%s: expected %s in 2022, got %s", name, tc.want, got)
		}
	}
	page, err := codex.SearchPage(ctx, "What does Linus manage?", amoxtli.WithSearchFilter(restricted.Filter...), amoxtli.WithSearchFacts(0))
	if err != nil || len(page.Facts) > 0 {
		t.Errorf("unexpected facts from a refused document: %+v, %v", page, err)
	}
}

func TestOntologyConfiguration(t *testing.T) {
	ctx := context.Background()

	codex := newFactsCodex(t, nil)
	if _, err := codex.QueryFacts(ctx, query.Query{}, amoxtli.FactOptions{}); !errors.Is(err, amoxtli.ErrNoOntology) {
		t.Errorf("expected ErrNoOntology, got %v", err)
	}
	if _, err := codex.RebuildFacts(ctx); !errors.Is(err, amoxtli.ErrNoOntology) {
		t.Errorf("expected ErrNoOntology, got %v", err)
	}
	if codex.Ontology() != nil {
		t.Error("expected no ontology")
	}

	// A broken rule is refused at once.
	broken := extract.Rule{Subject: extract.Entity("Planet", extract.Heading(1))}
	if _, err := amoxtli.New(ctx, amoxtli.WithStore(codex.store), amoxtli.WithIndex(codex.Index()), amoxtli.WithOntology(newFactsSchema(t), broken)); !errors.Is(err, extract.ErrInvalidRule) {
		t.Errorf("expected ErrInvalidRule, got %v", err)
	}

	// Facts would leave the content of an encrypted store in clear.
	key := strings.Repeat("k", 32)
	for _, tc := range []struct {
		options []gormStore.StoreOptionFunc
		want    error
	}{
		{[]gormStore.StoreOptionFunc{gormStore.WithEncryptionKey(key)}, gormStore.ErrClearFacts},
		{[]gormStore.StoreOptionFunc{gormStore.WithEncryptionKey(key), gormStore.WithClearFacts()}, nil},
	} {
		store, err := gormStore.NewSQLiteStore(filepath.Join(t.TempDir(), "store.sqlite"), tc.options...)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		encrypted, err := amoxtli.New(ctx, amoxtli.WithStore(store), amoxtli.WithIndex(codex.Index()), amoxtli.WithOntology(newFactsSchema(t), factsRules))
		if !errors.Is(err, tc.want) {
			t.Errorf("expected %v, got %v", tc.want, err)
		}
		if encrypted != nil {
			_ = encrypted.Close()
		}
		_ = store.Close()
	}
}

// TestSearchFacts checks that the facts come along with the results, from the
// documents the search may read, and change nothing to the results.
func TestSearchFacts(t *testing.T) {
	ctx := context.Background()
	codex := newFactsCodex(t, newFactsSchema(t), factsRules)

	indexSheet := func(path, access, name, tool string) {
		t.Helper()
		content := "# " + name + "\n\nIt is a project.\n\n## Tools\n\n- " + tool + "\n- IT\n"
		if err := codex.index(t, path, content, amoxtli.WithIndexFileMetadata(map[string]any{"_acl": []string{access}})); err != nil {
			t.Fatalf("%+v", err)
		}
	}
	indexSheet("/boreal.md", "everyone", "Boreal", "PostgreSQL")
	indexSheet("/austral.md", "board", "Austral", "PostgreSQL")

	const question = "Which project uses postgresql, and is it a big one?"

	subjects := func(about []ontology.EntityFacts) []string {
		names := []string{}
		for _, e := range about {
			for _, fact := range e.Facts {
				names = append(names, e.Entity.ID+": "+fact.Subject.String())
			}
		}
		return names
	}
	search := func(funcs ...amoxtli.SearchOption) *amoxtli.SearchPage {
		t.Helper()
		page, err := codex.SearchPage(ctx, question, funcs...)
		if err != nil {
			t.Fatalf("%+v", err)
		}
		return page
	}

	without, with := search(), search(amoxtli.WithSearchFacts(0))
	if without.Facts != nil {
		t.Errorf("unexpected facts: %+v", without.Facts)
	}
	if !reflect.DeepEqual(without.Results, with.Results) || len(with.Results) == 0 {
		t.Errorf("expected the same results, got %+v and %+v", without.Results, with.Results)
	}
	all := []string{"postgresql: Austral", "postgresql: Boreal"}
	if got := subjects(with.Facts); !slices.Equal(got, all) {
		t.Errorf("expected %q, got %q", all, got)
	}

	limited := search(amoxtli.WithSearchFacts(1)).Facts
	if len(limited) != 1 || len(limited[0].Facts) != 1 || limited[0].Total != 2 {
		t.Errorf("unexpected facts with a limit: %+v", limited)
	}

	// Neither the filter nor the collections of the search leak a document.
	allowed := amoxtli.WithSearchFilter(index.Any("_acl", "everyone"))
	if got := subjects(search(amoxtli.WithSearchFacts(0), allowed).Facts); !slices.Equal(got, all[1:]) {
		t.Errorf("expected %q with a filter, got %q", all[1:], got)
	}
	other, err := codex.CreateCollection(ctx, "other")
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if got := subjects(search(amoxtli.WithSearchFacts(0), amoxtli.WithSearchCollections(other)).Facts); len(got) > 0 {
		t.Errorf("unexpected facts from another collection: %q", got)
	}

	result, err := codex.SearchIterative(ctx, question, amoxtli.WithSearchFacts(0), allowed)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	if got := subjects(result.Facts); !slices.Equal(got, all[1:]) {
		t.Errorf("expected %q from the iterative search, got %q", all[1:], got)
	}

	// Only the first page has them.
	first := search(amoxtli.WithSearchFacts(0), amoxtli.WithSearchMaxResults(1))
	if first.NextCursor == "" || len(first.Facts) == 0 {
		t.Fatalf("unexpected first page: %+v", first)
	}
	if next := search(amoxtli.WithSearchFacts(0), amoxtli.WithSearchMaxResults(1), amoxtli.WithSearchCursor(first.NextCursor)); next.Facts != nil {
		t.Errorf("unexpected facts on the next page: %+v", next.Facts)
	}

	if _, err := newFactsCodex(t, nil).SearchPage(ctx, question, amoxtli.WithSearchFacts(0)); !errors.Is(err, amoxtli.ErrNoOntology) {
		t.Errorf("expected ErrNoOntology, got %v", err)
	}
}

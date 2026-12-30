package gorm

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"

	gormlite "github.com/ncruces/go-sqlite3/gormlite"
	gorm "gorm.io/gorm"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	// Embed the SQLite binary
	_ "github.com/ncruces/go-sqlite3/embed"
)

const testDocument = `# Title

Some introduction.

## Section A

Content of section A.

## Section B

Content of section B.
`

// TestStore runs the store conformance against SQLite (no docker required).
func TestStore(t *testing.T) {
	ctx := context.Background()

	dsn := filepath.Join(t.TempDir(), "store_test.sqlite")

	db, err := gorm.Open(gormlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("could not open database: %+v", errors.WithStack(err))
	}

	testStoreConformance(t, ctx, NewStore(db))
}

// TestStorePostgres runs the same conformance against a real PostgreSQL
// instance, validating that the gorm store is dialect-portable.
func TestStorePostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping: requires docker + postgres")
	}
	if os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}

	ctx := context.Background()

	dsn := startPostgresContainer(t, ctx)

	store, err := NewPostgresStore(ctx, dsn)
	if err != nil {
		t.Fatalf("could not create postgres store: %+v", errors.WithStack(err))
	}

	testStoreConformance(t, ctx, store)

	target, err := NewSQLiteStore(filepath.Join(t.TempDir(), "store.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer target.Close()

	testSectionTree(t, ctx, store, target)
}

func testStoreConformance(t *testing.T, ctx context.Context, store *Store) {
	coll, err := store.CreateCollection(ctx, "test")
	if err != nil {
		t.Fatalf("could not create collection: %+v", errors.WithStack(err))
	}

	doc, err := markdown.Parse([]byte(testDocument))
	if err != nil {
		t.Fatalf("could not parse document: %+v", errors.WithStack(err))
	}

	source, _ := url.Parse("https://example.net/test.md")
	doc.SetSource(source)
	doc.AddCollection(coll)
	// The date is deliberately given in a non-UTC zone: the write path must
	// canonicalize it, since lexicographic comparison of stored dates is only
	// chronological on a canonical format.
	published := time.Date(2026, 7, 13, 14, 0, 0, 0, time.FixedZone("CEST", 2*3600))
	doc.SetMetadata(map[string]any{"author": "william", "year": float64(2026), "published": published, ingest.MetadataKeyLang: "en"})

	if err := store.SaveDocuments(ctx, doc); err != nil {
		t.Fatalf("could not save document: %+v", errors.WithStack(err))
	}

	persisted, err := store.GetDocumentByID(ctx, doc.ID())
	if err != nil {
		t.Fatalf("could not retrieve document: %+v", errors.WithStack(err))
	}

	if e, g := source.String(), persisted.Source().String(); e != g {
		t.Errorf("persisted.Source(): expected %s, got %s", e, g)
	}

	// Metadata roundtrip: via the document capability and the MetadataProvider
	// lookup used by search filtering (exercises the JSON column for both the
	// SQLite and PostgreSQL dialects).
	if g := model.Metadata(persisted); g["author"] != "william" {
		t.Errorf("persisted metadata author: expected william, got %v", g["author"])
	}
	bySource, err := store.GetDocumentsMetadataBySources(ctx, []string{source.String()})
	if err != nil {
		t.Fatalf("GetDocumentsMetadataBySources: %+v", errors.WithStack(err))
	}
	stored := bySource[source.String()]
	if stored["author"] != "william" || stored["year"].(float64) != 2026 {
		t.Errorf("metadata by source: unexpected %+v", stored)
	}
	if e, g := "2026-07-13T12:00:00.000000000Z", stored["published"]; e != g {
		t.Errorf("stored date should be canonicalized to %s, got %v", e, g)
	}
	// What was written must be filterable by the same instant expressed in any
	// zone — the property the whole canonicalization exists for.
	filter := index.Filter{index.Eq("published", published.UTC()), index.Gt("published", published.Add(-time.Hour))}
	if !filter.Matches(stored) {
		t.Errorf("stored metadata %+v should satisfy %#v", stored, filter)
	}

	if e, g := 1, len(persisted.Collections()); e != g {
		t.Errorf("len(persisted.Collections()): expected %d, got %d", e, g)
	}

	documents, total, err := store.QueryDocumentsByCollectionID(ctx, coll.ID(), ingest.QueryDocumentsOptions{})
	if err != nil {
		t.Fatalf("could not query documents: %+v", errors.WithStack(err))
	}

	if e, g := int64(1), total; e != g {
		t.Errorf("total: expected %d, got %d", e, g)
	}

	if e, g := 1, len(documents); e != g {
		t.Fatalf("len(documents): expected %d, got %d", e, g)
	}

	// Sections should exist for the persisted document (exercises Branch scan).
	sectionIDs := make(map[string]bool)
	for _, s := range persisted.Sections() {
		sectionIDs[string(s.ID())] = true
		// Branch() reads the driver-scanned Branch column.
		if len(s.Branch()) == 0 {
			t.Errorf("section %s: expected a non-empty branch", s.ID())
		}
	}
	if len(sectionIDs) == 0 {
		t.Errorf("expected persisted document to have sections")
	}

	// Collection stats, including the language inventory. The tally walks the
	// documents/collections join table, so running here covers both dialects.
	stats, err := store.GetCollectionStats(ctx, coll.ID())
	if err != nil {
		t.Fatalf("could not get collection stats: %+v", errors.WithStack(err))
	}
	if e, g := int64(1), stats.TotalDocuments; e != g {
		t.Errorf("stats.TotalDocuments: expected %d, got %d", e, g)
	}
	if e, g := int64(1), stats.Languages["en"]; e != g {
		t.Errorf("stats.Languages[\"en\"]: expected %d, got %d (languages: %+v)", e, g, stats.Languages)
	}

	// ListCollections (pipeline.CollectionLister)
	listed, err := store.ListCollections(ctx, nil)
	if err != nil {
		t.Fatalf("could not list collections: %+v", errors.WithStack(err))
	}
	if e, g := 1, len(listed); e != g {
		t.Errorf("len(listed): expected %d, got %d", e, g)
	}

	// Delete by source
	if err := store.DeleteDocumentBySource(ctx, source); err != nil {
		t.Fatalf("could not delete document: %+v", errors.WithStack(err))
	}

	if _, err := store.GetDocumentByID(ctx, doc.ID()); !errors.Is(err, ingest.ErrNotFound) {
		t.Errorf("expected ingest.ErrNotFound after deletion, got %v", err)
	}
}

const nestedTestDocument = `# Works

introduction

## Roof

slate

### Ridge

zinc

### Gutter

copper

## Cellar

lime
`

// Whatever reads a whole document gets the sections it was saved with: indexes
// and snapshots are made from it.
func testSectionTree(t *testing.T, ctx context.Context, store, target *Store) {
	coll, err := store.CreateCollection(ctx, "nested")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	doc, err := markdown.Parse([]byte(nestedTestDocument))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	source, _ := url.Parse("https://example.net/nested.md")
	doc.SetSource(source)
	doc.AddCollection(coll)
	if err := store.SaveDocuments(ctx, doc); err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	want := describeSections(t, doc)
	if len(want) != 5 || !strings.Contains(want[2], "zinc") || !strings.HasPrefix(want[2], "3 ") {
		t.Fatalf("unexpected sections: %q", want)
	}

	read := map[string]func() (model.Document, error){
		"by identifier": func() (model.Document, error) { return store.GetDocumentByID(ctx, doc.ID()) },
		"by source": func() (model.Document, error) {
			documents, _, err := store.QueryDocuments(ctx, ingest.QueryDocumentsOptions{MatchingSource: source})
			if err != nil || len(documents) != 1 {
				return nil, errors.Errorf("%d documents: %v", len(documents), err)
			}
			return documents[0], nil
		},
		"by collection": func() (model.Document, error) {
			documents, _, err := store.QueryDocumentsByCollectionID(ctx, coll.ID(), ingest.QueryDocumentsOptions{})
			if err != nil || len(documents) != 1 {
				return nil, errors.Errorf("%d documents: %v", len(documents), err)
			}
			return documents[0], nil
		},
		"from a snapshot": func() (model.Document, error) {
			snapshot, err := store.GenerateSnapshot(ctx)
			if err != nil {
				return nil, err
			}
			defer snapshot.Close()
			if err := target.RestoreSnapshot(ctx, snapshot); err != nil {
				return nil, err
			}
			return target.GetDocumentByID(ctx, doc.ID())
		},
	}
	for name, fn := range read {
		got, err := fn()
		if err != nil {
			t.Fatalf("%s: %+v", name, err)
		}
		if sections := describeSections(t, got); !slices.Equal(sections, want) {
			t.Errorf("%s: expected\n%s\ngot\n%s", name, strings.Join(want, "\n"), strings.Join(sections, "\n"))
		}
	}
}

// The blanks around a section are left out: the parsed content keeps a final
// newline that the stored one loses.
func describeSections(t *testing.T, doc model.Document) []string {
	t.Helper()

	var described []string
	var describe func(parent model.SectionID, sections []model.Section)
	describe = func(parent model.SectionID, sections []model.Section) {
		for _, s := range sections {
			content, err := s.Content()
			if err != nil {
				t.Fatalf("%+v", errors.WithStack(err))
			}
			described = append(described, fmt.Sprintf("%d %s in %q, branch %v, [%d:%d] %q", s.Level(), s.ID(), parent, s.Branch(), s.Start(), s.End(), strings.TrimSpace(string(content))))
			describe(s.ID(), s.Sections())
		}
	}
	describe("", doc.Sections())
	return described
}

func TestSectionTree(t *testing.T) {
	stores := make([]*Store, 2)
	for i := range stores {
		store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "store.sqlite"))
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		defer store.Close()
		stores[i] = store
	}

	testSectionTree(t, context.Background(), stores[0], stores[1])
}

func startPostgresContainer(t *testing.T, ctx context.Context) string {
	t.Helper()

	t.Logf("Starting postgres container")

	postgresContainer, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg17",
		tcpostgres.WithDatabase("amoxtli"),
		tcpostgres.WithUsername("amoxtli"),
		tcpostgres.WithPassword("amoxtli"),
		tcpostgres.BasicWaitStrategies(),
	)
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(postgresContainer); err != nil {
			t.Fatalf("failed to terminate container: %+v", errors.WithStack(err))
		}
	})
	if err != nil {
		t.Fatalf("failed to start container: %+v", err)
	}

	connectionStr, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("failed to get connection string: %+v", errors.WithStack(err))
	}

	return connectionStr
}

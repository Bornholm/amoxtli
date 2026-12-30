package gorm

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

func TestDocumentFilters(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "store.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testDocumentFilters(t, context.Background(), store)
}

func TestDocumentFiltersPostgres(t *testing.T) {
	if testing.Short() || os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}

	ctx := context.Background()

	store, err := NewPostgresStore(ctx, startPostgresContainer(t, ctx))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testDocumentFilters(t, ctx, store)
}

// Every filter applies, alone or with others, with a collection or without:
// `amoxtli doc delete` deletes whatever these queries return.
func testDocumentFilters(t *testing.T, ctx context.Context, store *Store) {
	coll, err := store.CreateCollection(ctx, "filters")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	for _, path := range []string{"old/a", "old/orphan", "new/a", "new/orphan"} {
		doc, err := markdown.Parse([]byte("# Title\n\ntext\n"))
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		doc.SetSource(&url.URL{Scheme: "file", Path: "/" + path})
		if !strings.HasSuffix(path, "orphan") {
			doc.AddCollection(coll)
		}
		if err := store.SaveDocuments(ctx, doc); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
	}

	pattern, yes, no := "/old/", true, false
	source := &url.URL{Scheme: "file", Path: "/new/a"}

	for name, tc := range map[string]struct {
		opts            ingest.QueryDocumentsOptions
		all, collection []string
	}{
		"none":                 {ingest.QueryDocumentsOptions{}, []string{"new/a", "new/orphan", "old/a", "old/orphan"}, []string{"new/a", "old/a"}},
		"pattern":              {ingest.QueryDocumentsOptions{SourcePattern: &pattern}, []string{"old/a", "old/orphan"}, []string{"old/a"}},
		"orphaned":             {ingest.QueryDocumentsOptions{Orphaned: &yes}, []string{"new/orphan", "old/orphan"}, nil},
		"not orphaned":         {ingest.QueryDocumentsOptions{Orphaned: &no}, []string{"new/a", "old/a"}, []string{"new/a", "old/a"}},
		"source":               {ingest.QueryDocumentsOptions{MatchingSource: source}, []string{"new/a"}, []string{"new/a"}},
		"pattern and orphaned": {ingest.QueryDocumentsOptions{SourcePattern: &pattern, Orphaned: &yes}, []string{"old/orphan"}, nil},
		"pattern and source":   {ingest.QueryDocumentsOptions{SourcePattern: &pattern, MatchingSource: source}, nil, nil},
	} {
		check := func(where string, want []string, documents []model.PersistedDocument, total int64, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s, %s: %+v", name, where, errors.WithStack(err))
			}
			var got []string
			for _, d := range documents {
				got = append(got, strings.TrimPrefix(d.Source().Path, "/"))
			}
			slices.Sort(got)
			if !slices.Equal(got, want) || total != int64(len(want)) {
				t.Errorf("%s, %s: expected %q, got %q (total: %d)", name, where, want, got, total)
			}
		}

		documents, total, err := store.QueryDocuments(ctx, tc.opts)
		check("all documents", tc.all, documents, total, err)

		documents, total, err = store.QueryDocumentsByCollectionID(ctx, coll.ID(), tc.opts)
		check("a collection", tc.collection, documents, total, err)
	}
}

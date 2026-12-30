package gorm

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

func TestListDocuments(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "store.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testListDocumentsOrder(t, context.Background(), store)
	testListDocumentsWhileWriting(t, context.Background(), store)
}

func TestListDocumentsPostgres(t *testing.T) {
	if testing.Short() || os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}

	ctx := context.Background()

	store, err := NewPostgresStore(ctx, startPostgresContainer(t, ctx))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testListDocumentsOrder(t, ctx, store)
	testListDocumentsWhileWriting(t, ctx, store)
}

// A filter that every document matches gives the pages of the listing without
// a filter, whatever the order.
func testListDocumentsOrder(t *testing.T, ctx context.Context, store *Store) {
	coll, err := store.CreateCollection(ctx, "order")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	// Saved two by two: the documents of a pair may share their date. Names that a
	// collation does not sort like their bytes.
	for _, pair := range [][]string{{"b", "C"}, {"_d", "a"}, {"B", "c-d"}, {"cd", "A"}} {
		if err := store.SaveDocuments(ctx,
			newWalkedDocument(t, "file:///order/"+pair[0], coll),
			newWalkedDocument(t, "file:///order/"+pair[1], coll),
		); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		time.Sleep(2 * time.Millisecond)
	}

	id, unknown := coll.ID(), model.CollectionID("")
	everything := index.Filter{index.NotExists("missing")}

	for _, collection := range []*model.CollectionID{nil, &id, &unknown} {
		for _, by := range []string{"", "source", "created_at"} {
			for _, order := range []string{"", "asc", "desc", "ASC"} {
				for _, page := range []int{0, 1, 2, 3, math.MaxInt} {
					limit := 3
					opts := ingest.QueryDocumentsOptions{Limit: &limit, Page: &page}
					if by != "" {
						opts.SortBy = &by
					}
					if order != "" {
						opts.SortOrder = &order
					}

					filtered, total, err := ingest.ListDocuments(ctx, store, collection, everything, opts)
					if err != nil {
						t.Fatalf("%+v", errors.WithStack(err))
					}

					if page == math.MaxInt {
						if len(filtered) != 0 {
							t.Errorf("expected nothing on the last possible page, got %q", listedPaths(filtered))
						}
						continue
					}

					all, allTotal, err := ingest.ListDocuments(ctx, store, collection, nil, opts)
					if err != nil {
						t.Fatalf("%+v", errors.WithStack(err))
					}

					name := fmt.Sprintf("collection %v, sort %q %q, page %d", collection, by, order, page)
					if got, want := listedPaths(filtered), listedPaths(all); !slices.Equal(got, want) {
						t.Errorf("%s: expected %q, got %q", name, want, got)
					}

					want := int64(8)
					if collection == &unknown {
						want = 0
					}
					if total != want || allTotal != want {
						t.Errorf("%s: expected a total of %d, got %d and %d without a filter", name, want, total, allTotal)
					}
				}
			}
		}
	}
}

// writingStore runs a function once, after its first query.
type writingStore struct {
	*Store
	write func()
}

func (s *writingStore) QueryDocuments(ctx context.Context, opts ingest.QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
	defer s.writeOnce()

	return s.Store.QueryDocuments(ctx, opts)
}

func (s *writingStore) QueryDocumentsByCollectionID(ctx context.Context, id model.CollectionID, opts ingest.QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
	defer s.writeOnce()

	return s.Store.QueryDocumentsByCollectionID(ctx, id, opts)
}

func (s *writingStore) writeOnce() {
	if s.write != nil {
		s.write()
		s.write = nil
	}
}

// A document saved again while the headers are read is neither missed nor
// counted twice.
func testListDocumentsWhileWriting(t *testing.T, ctx context.Context, store *Store) {
	// More than a page of a walk.
	const count = 600

	coll, err := store.CreateCollection(ctx, "writing")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	save := func(from, to int) {
		documents := make([]model.Document, 0, to-from)
		for i := from; i < to; i++ {
			documents = append(documents, newWalkedDocument(t, fmt.Sprintf("file:///writing/%04d", i), coll))
		}
		if err := store.SaveDocuments(ctx, documents...); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
	}
	save(0, count)

	id, limit, pattern := coll.ID(), 2*count, "/writing/"

	for name, collection := range map[string]*model.CollectionID{"all": nil, "collection": &id} {
		// Among the documents already read as well as those to come.
		written := false
		writing := &writingStore{Store: store, write: func() {
			save(0, 20)
			save(count-20, count)
			written = true
		}}

		documents, total, err := ingest.ListDocuments(ctx, writing, collection, index.Filter{index.NotExists("missing")}, ingest.QueryDocumentsOptions{Limit: &limit, SourcePattern: &pattern})
		if err != nil {
			t.Fatalf("%s: %+v", name, errors.WithStack(err))
		}

		paths := listedPaths(documents)
		slices.Sort(paths)
		if distinct := len(slices.Compact(paths)); !written || total != count || distinct != count {
			t.Errorf("%s: expected %d documents, got %d of which %d distinct (written: %t)", name, count, total, distinct, written)
		}
	}
}

func listedPaths(documents []model.PersistedDocument) []string {
	paths := make([]string, 0, len(documents))
	for _, d := range documents {
		paths = append(paths, d.Source().Path)
	}

	return paths
}

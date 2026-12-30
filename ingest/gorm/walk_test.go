package gorm

import (
	"context"
	"encoding/gob"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/task"
	"github.com/pkg/errors"
	gorm "gorm.io/gorm"
)

func TestWalkWhileWriting(t *testing.T) {
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "store.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testWalkWhileWriting(t, context.Background(), store)
	testReadWholeDocument(t, context.Background(), store)
	testPagesOfDocumentsSavedAgain(t, context.Background(), store)
}

func TestWalkWhileWritingPostgres(t *testing.T) {
	if testing.Short() || os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}

	ctx := context.Background()

	store, err := NewPostgresStore(ctx, startPostgresContainer(t, ctx))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	testWalkWhileWriting(t, ctx, store)
	testReadWholeDocument(t, ctx, store)
	testPagesOfDocumentsSavedAgain(t, ctx, store)
}

// Whatever reads all the documents gets every one stored from the start to the
// end, once, while others are saved, saved again and deleted.
func testWalkWhileWriting(t *testing.T, ctx context.Context, store *Store) {
	// More than a page of a walk.
	const count = 600

	coll, err := store.CreateCollection(ctx, "walk")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	sourceOf := func(i int) string {
		// Names that a collation does not sort like their bytes.
		return fmt.Sprintf("file:///%s/%04d.md", []string{"a", "B", "%C3%A9", "_c", "c-d"}[i%5], i)
	}

	walks := map[string]func(visit func(source string)) error{
		"headers": func(visit func(source string)) error {
			return ingest.WalkDocumentHeaders(ctx, store, nil, ingest.QueryDocumentsOptions{}, func(doc model.PersistedDocument) error {
				visit(doc.Source().String())
				return nil
			})
		},
		"headers of collections": func(visit func(source string)) error {
			collections := []model.CollectionID{coll.ID(), coll.ID()}
			return ingest.WalkDocumentHeaders(ctx, store, collections, ingest.QueryDocumentsOptions{}, func(doc model.PersistedDocument) error {
				visit(doc.Source().String())
				return nil
			})
		},
		"documents": func(visit func(source string)) error {
			return ingest.WalkDocuments(ctx, store, nil, func(doc model.PersistedDocument) error {
				visit(doc.Source().String())
				return nil
			})
		},
		"snapshot": func(visit func(source string)) error {
			snapshot, err := store.GenerateSnapshot(ctx)
			if err != nil {
				return err
			}
			defer snapshot.Close()

			decoder := gob.NewDecoder(snapshot)
			for {
				var doc SnapshottedDocument
				if err := decoder.Decode(&doc); errors.Is(err, io.EOF) {
					return nil
				} else if err != nil {
					return err
				}
				visit(doc.Source)
			}
		},
		"reindex": func(visit func(source string)) error {
			events := make(chan task.Event)
			go func() {
				for range events {
				}
			}()
			defer close(events)

			handler := ingest.NewReindexHandler(store, &visitedIndex{visit: visit}, 0)
			return handler.Handle(ctx, ingest.NewReindexTask(""), events)
		},
	}

	for name, walk := range walks {
		t.Run(name, func(t *testing.T) {
			var documents []model.Document
			for i := range count {
				documents = append(documents, newWalkedDocument(t, sourceOf(i), coll))
			}
			if err := store.SaveDocuments(ctx, documents...); err != nil {
				t.Fatalf("%+v", errors.WithStack(err))
			}

			visits := map[string]int{}
			deleted := map[string]bool{}

			err := walk(func(source string) {
				visits[source]++
				if len(visits) != 20 {
					return
				}

				// Both among the visited ones and those to come.
				var saved []model.Document
				var visited, coming int
				for i := range count {
					s := sourceOf(i)
					n := &coming
					if visits[s] > 0 {
						n = &visited
					}
					switch *n++; {
					case *n <= 10:
						saved = append(saved, newWalkedDocument(t, s, coll))
					case *n <= 15:
						deleted[s] = true
						u, _ := url.Parse(s)
						if err := store.DeleteDocumentBySource(ctx, u); err != nil {
							t.Fatalf("%+v", errors.WithStack(err))
						}
					}
				}
				for i := range 10 {
					saved = append(saved, newWalkedDocument(t, fmt.Sprintf("file:///%d/new.md", i), coll))
				}
				if err := store.SaveDocuments(ctx, saved...); err != nil {
					t.Fatalf("%+v", errors.WithStack(err))
				}
			})
			if err != nil {
				t.Fatalf("%+v", errors.WithStack(err))
			}

			for i := range 10 {
				u, _ := url.Parse(fmt.Sprintf("file:///%d/new.md", i))
				if err := store.DeleteDocumentBySource(ctx, u); err != nil {
					t.Fatalf("%+v", errors.WithStack(err))
				}
			}

			if len(deleted) != 10 {
				t.Fatalf("%d documents deleted", len(deleted))
			}

			missed, repeated := 0, 0
			for i := range count {
				switch n := visits[sourceOf(i)]; {
				case n > 1:
					repeated++
				case n == 0 && !deleted[sourceOf(i)]:
					missed++
				}
			}
			if missed != 0 || repeated != 0 {
				t.Errorf("%d documents missed, %d read more than once", missed, repeated)
			}
		})
	}
}

// A document saved again between the query of its row and those of its sections
// and collections still comes whole.
func testReadWholeDocument(t *testing.T, ctx context.Context, store *Store) {
	const source = "file:///whole.md"

	coll, err := store.CreateCollection(ctx, "whole")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	if err := store.SaveDocuments(ctx, newWalkedDocument(t, source, coll)); err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	saved := false
	err = store.DB().Callback().Query().Before("gorm:preload").Register("test:save_again", func(db *gorm.DB) {
		if _, ok := db.Statement.Dest.(*Document); !ok || saved || len(db.Statement.Preloads) == 0 {
			return
		}
		saved = true
		if err := store.SaveDocuments(ctx, newWalkedDocument(t, source, coll)); err != nil {
			t.Errorf("%+v", errors.WithStack(err))
		}
	})
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer func() {
		_ = store.DB().Callback().Query().Remove("test:save_again")
	}()

	doc, err := store.readWholeDocument(ctx, source)
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	if !saved {
		t.Fatal("the document was not saved again during its reading")
	}
	if sections, collections := len(doc.Sections()), len(doc.Collections()); sections != 1 || collections != 1 {
		t.Errorf("%d sections and %d collections", sections, collections)
	}
}

// Saving a document again leaves it on its page.
func testPagesOfDocumentsSavedAgain(t *testing.T, ctx context.Context, store *Store) {
	coll, err := store.CreateCollection(ctx, "pages")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	const prefix = "pages://host/"
	save := func(numbers ...int) {
		for _, n := range numbers {
			if err := store.SaveDocuments(ctx, newWalkedDocument(t, fmt.Sprintf("%s%d.md", prefix, n), coll)); err != nil {
				t.Fatalf("%+v", errors.WithStack(err))
			}
		}
	}

	digests := func(page, limit int) ([]string, error) {
		found, err := store.ListDocumentDigests(ctx, prefix, page, limit)
		var sources []string
		for _, d := range found {
			sources = append(sources, d.Source)
		}
		return sources, err
	}
	documents := func(page, limit int) ([]string, error) {
		found, _, err := store.QueryDocuments(ctx, ingest.QueryDocumentsOptions{Page: &page, Limit: &limit, HeaderOnly: true})
		var sources []string
		for _, d := range found {
			sources = append(sources, d.Source().String())
		}
		return sources, err
	}

	// The documents of the other tests.
	if err := store.DB().Where("source NOT LIKE ?", prefix+"%").Delete(&Document{}).Error; err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	for name, query := range map[string]func(page, limit int) ([]string, error){"digests": digests, "documents": documents} {
		save(1, 2, 3, 4, 5, 6)

		seen := map[string]int{}
		for page := 0; ; page++ {
			sources, err := query(page, 3)
			if err != nil {
				t.Fatalf("%s: %+v", name, errors.WithStack(err))
			}
			if len(sources) == 0 {
				break
			}
			for _, s := range sources {
				seen[s]++
			}
			save(1, 2)
		}

		for n := 1; n <= 6; n++ {
			if source := fmt.Sprintf("%s%d.md", prefix, n); seen[source] != 1 {
				t.Errorf("%s: %s read %d times", name, source, seen[source])
			}
		}
	}
}

func newWalkedDocument(t *testing.T, source string, coll model.Collection) model.Document {
	t.Helper()

	doc, err := markdown.Parse([]byte("# Title\n\ntext\n"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	u, err := url.Parse(source)
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	doc.SetSource(u)
	doc.AddCollection(coll)

	return doc
}

type anyIndex = index.Index

type visitedIndex struct {
	anyIndex
	visit func(source string)
}

func (i *visitedIndex) Index(ctx context.Context, doc model.Document, funcs ...index.OptionFunc) error {
	i.visit(doc.Source().String())
	return nil
}

func (i *visitedIndex) DeleteBySource(ctx context.Context, source *url.URL) error { return nil }

func TestQueryDocumentsOrder(t *testing.T) {
	ctx := context.Background()

	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "store.sqlite"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer store.Close()

	coll, err := store.CreateCollection(ctx, "order")
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	for _, name := range []string{"b", "c", "a"} {
		if err := store.SaveDocuments(ctx, newWalkedDocument(t, "file:///"+name, coll)); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		time.Sleep(2 * time.Millisecond)
	}

	for _, tc := range []struct{ by, order, all, collection string }{
		{"", "", "abc", "acb"},
		{"source", "asc", "abc", "abc"},
		{"source", "", "cba", "cba"},
		{"created_at", "asc", "bca", "bca"},
		{"", "desc", "acb", "acb"},
	} {
		opts := ingest.QueryDocumentsOptions{HeaderOnly: true}
		if tc.by != "" {
			opts.SortBy = &tc.by
		}
		if tc.order != "" {
			opts.SortOrder = &tc.order
		}

		all, _, err := store.QueryDocuments(ctx, opts)
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		collection, _, err := store.QueryDocumentsByCollectionID(ctx, coll.ID(), opts)
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}

		names := func(documents []model.PersistedDocument) (names string) {
			for _, d := range documents {
				names += d.Source().Path[1:]
			}
			return names
		}
		if got := names(all); got != tc.all {
			t.Errorf("sort %q %q: expected %s, got %s", tc.by, tc.order, tc.all, got)
		}
		if got := names(collection); got != tc.collection {
			t.Errorf("sort %q %q in a collection: expected %s, got %s", tc.by, tc.order, tc.collection, got)
		}
	}
}

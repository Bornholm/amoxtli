package gorm

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pkg/errors"
)

// SQLite does not index foreign keys by itself, and a cascade without an index
// reads the whole table for each deleted row. A database created without the
// indexes gets them when it is opened.
func TestSectionReferencesAreIndexed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")

	open := func() *Store {
		t.Helper()
		store, err := NewSQLiteStore(path)
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		if _, err := store.getDatabase(context.Background()); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		return store
	}

	indexes := []string{"idx_sections_document_id", "idx_sections_parent_id"}

	store := open()
	for _, name := range indexes {
		if err := store.DB().Migrator().DropIndex(&Section{}, name); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	store = open()
	defer store.Close()
	for _, name := range indexes {
		if !store.DB().Migrator().HasIndex(&Section{}, name) {
			t.Errorf("index %s is missing", name)
		}
	}
}

package gorm

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

// Counting the languages runs on every search that may be translated: on SQLite
// it must not go through the content of the documents. A database created
// without the index gets it when it is opened.
func TestLanguagesAreCountedWithoutReadingTheContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")

	open := func() (*Store, *gorm.DB) {
		t.Helper()
		store, err := NewSQLiteStore(path)
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		db, err := store.getDatabase(context.Background())
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		return store, db
	}

	store, db := open()
	if err := db.Exec("DROP INDEX idx_documents_id_metadata").Error; err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	if err := store.Close(); err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}

	store, db = open()
	defer store.Close()

	for name, ids := range map[string][]model.CollectionID{
		"whole corpus":    nil,
		"one collection":  {"a"},
		"two collections": {"a", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			query := metadataQuery(db.Session(&gorm.Session{DryRun: true}), ids).Find(&[]Document{}).Statement

			var plan []struct{ Detail string }
			if err := db.Raw("EXPLAIN QUERY PLAN "+query.SQL.String(), query.Vars...).Scan(&plan).Error; err != nil {
				t.Fatalf("%+v", errors.WithStack(err))
			}

			var details []string
			for _, step := range plan {
				details = append(details, step.Detail)
			}
			if got := strings.Join(details, "\n"); !strings.Contains(got, "COVERING INDEX idx_documents_id_metadata") {
				t.Errorf("the documents are read from their table:\n%s\n%s", query.SQL.String(), got)
			}
		})
	}
}

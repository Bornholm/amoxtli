package gorm

import (
	"context"

	"github.com/bornholm/amoxtli/internal/syncx"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

// createGetDatabase defers the migration to the first use of the store. It is
// tried again after a failure: another process may hold the write lock of the
// database for longer than busy_timeout.
func createGetDatabase(db *gorm.DB, models ...any) func(ctx context.Context) (*gorm.DB, error) {
	migrate := syncx.OnceSuccess(func(context.Context) error {
		if err := dropFormerFacts(db); err != nil {
			return errors.WithStack(err)
		}

		if err := db.AutoMigrate(models...); err != nil {
			return errors.WithStack(err)
		}

		return errors.WithStack(indexMetadata(db))
	})

	return func(ctx context.Context) (*gorm.DB, error) {
		if err := migrate(ctx); err != nil {
			return nil, errors.WithStack(err)
		}

		return db, nil
	}
}

// indexMetadata gives SQLite a way to read the metadata of every document
// without their content. SQLite stores the columns of a row one after the other,
// metadata last: reading it from the table goes through the whole content. The
// index holds a copy of it.
//
// PostgreSQL does not need it, as it stores large values out of the row, and
// limits the size of an index entry.
func indexMetadata(db *gorm.DB) error {
	if db.Name() != "sqlite" {
		return nil
	}

	return errors.WithStack(db.Exec("CREATE INDEX IF NOT EXISTS idx_documents_id_metadata ON documents (id, metadata)").Error)
}

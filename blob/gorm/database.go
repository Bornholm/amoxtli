package gorm

import (
	"context"

	"github.com/bornholm/amoxtli/internal/syncx"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

// createGetDatabase defers the auto-migration to the first use of the store,
// the same mechanism as ingest/gorm: a store built on a shared connection must
// not migrate at construction time. A failed migration is tried again.
func createGetDatabase(db *gorm.DB, models ...any) func(ctx context.Context) (*gorm.DB, error) {
	migrate := syncx.OnceSuccess(func(context.Context) error {
		return errors.WithStack(db.AutoMigrate(models...))
	})

	return func(ctx context.Context) (*gorm.DB, error) {
		if err := migrate(ctx); err != nil {
			return nil, errors.WithStack(err)
		}

		return db, nil
	}
}

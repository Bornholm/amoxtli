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

		return errors.WithStack(db.AutoMigrate(models...))
	})

	return func(ctx context.Context) (*gorm.DB, error) {
		if err := migrate(ctx); err != nil {
			return nil, errors.WithStack(err)
		}

		return db, nil
	}
}

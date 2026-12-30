package relevancedata

import (
	"context"

	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// WalkStore returns a walk over every section of every document of the store,
// for Sample.
func WalkStore(ctx context.Context, store ingest.Store) func(func(model.Section) error) error {
	return func(fn func(model.Section) error) error {
		return ingest.WalkDocuments(ctx, store, nil, func(doc model.PersistedDocument) error {
			return errors.WithStack(model.WalkSections(doc, fn))
		})
	}
}

package backup

import (
	"context"

	"github.com/bornholm/amoxtli/model"
)

// Restorable is implemented by what can be made again from the documents once
// they are restored, and needs no snapshot of its own.
type Restorable interface {
	RestoreDocuments(ctx context.Context, documents []model.Document) error
}

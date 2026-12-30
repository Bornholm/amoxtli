package ingest

import (
	"context"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/model"
)

// offsetOnlyStore knows nothing of QueryDocumentsOptions.AfterSource.
type offsetOnlyStore struct {
	blobTestStore
}

func (s *offsetOnlyStore) QueryDocuments(ctx context.Context, opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
	opts.AfterSource = nil

	return s.blobTestStore.QueryDocuments(ctx, opts)
}

// Such a store returns its first page forever: the walk must fail.
func TestWalkDocumentHeadersUnsupportedStore(t *testing.T) {
	store := &offsetOnlyStore{blobTestStore{documents: []model.Document{newBlobDocument("a", ""), newBlobDocument("b", "")}}}

	err := WalkDocumentHeaders(context.Background(), store, nil, QueryDocumentsOptions{}, func(doc model.PersistedDocument) error {
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "AfterSource") {
		t.Errorf("unexpected error: %v", err)
	}
}

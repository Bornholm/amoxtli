package ingest

import (
	"context"
	"slices"
	"strings"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// ListDocuments returns a page of the documents, headers only, whose metadata
// match the filter, with the total number of those that do; a nil collection means
// all the documents, in any collection or none. The filters, the paging and the order of opts apply
// as they do in the queries of the store, except AfterSource.
//
// The store does not know the metadata filters: with one, every header is read
// and those of all the matching documents are kept in memory, whatever the page.
// The store has to support AfterSource then, as for WalkDocumentHeaders.
func ListDocuments(ctx context.Context, store Store, collection *model.CollectionID, filter index.Filter, opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
	opts.HeaderOnly = true
	opts.AfterSource = nil

	if len(filter) == 0 {
		var (
			documents []model.PersistedDocument
			total     int64
			err       error
		)

		if collection == nil {
			documents, total, err = store.QueryDocuments(ctx, opts)
		} else {
			documents, total, err = store.QueryDocumentsByCollectionID(ctx, *collection, opts)
		}
		if err != nil {
			return nil, 0, errors.WithStack(err)
		}

		return documents, total, nil
	}

	if err := filter.Validate(); err != nil {
		return nil, 0, errors.WithStack(err)
	}

	var collections []model.CollectionID
	if collection != nil {
		collections = append(collections, *collection)
	}

	var matching []model.PersistedDocument

	err := WalkDocumentHeaders(ctx, store, collections, opts, func(doc model.PersistedDocument) error {
		if filter.Matches(model.Metadata(doc)) {
			matching = append(matching, doc)
		}

		return nil
	})
	if err != nil {
		return nil, 0, errors.WithStack(err)
	}

	sortWalkedDocuments(matching, collection != nil, opts)

	limit, page := 10, 0
	if opts.Limit != nil {
		limit = *opts.Limit
	}
	if opts.Page != nil {
		page = max(*opts.Page, 0)
	}

	total := int64(len(matching))

	// Compared this way, a huge page number does not overflow.
	if limit <= 0 || page > len(matching)/limit {
		return nil, total, nil
	}

	matching = matching[page*limit:]

	return matching[:min(limit, len(matching))], total, nil
}

// sortWalkedDocuments puts documents read by ascending source in the order that
// the queries of the store give. It never compares two sources: only the
// database knows its collation.
func sortWalkedDocuments(documents []model.PersistedDocument, inCollection bool, opts QueryDocumentsOptions) {
	if !inCollection && opts.SortBy == nil && opts.SortOrder == nil {
		return
	}

	ascending := opts.SortOrder != nil && strings.EqualFold(*opts.SortOrder, "asc")

	if opts.SortBy != nil && *opts.SortBy == "source" {
		if !ascending {
			slices.Reverse(documents)
		}

		return
	}

	slices.SortStableFunc(documents, func(a, b model.PersistedDocument) int {
		if ascending {
			return a.CreatedAt().Compare(b.CreatedAt())
		}

		return b.CreatedAt().Compare(a.CreatedAt())
	})
}

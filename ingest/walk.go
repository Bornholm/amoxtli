package ingest

import (
	"context"
	"net/url"

	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// walkPageSize is the number of document headers read per store query.
const walkPageSize = 500

// WalkDocumentHeaders calls fn on the header of every stored document, or of
// those of some collections, each once and by source within a collection. A
// document stored during the whole walk is never missed, even when others, or
// itself, are saved or deleted meanwhile. An error of fn stops it.
//
// The filters of opts apply; its paging and its order do not.
func WalkDocumentHeaders(ctx context.Context, store Store, collections []model.CollectionID, opts QueryDocumentsOptions, fn func(doc model.PersistedDocument) error) error {
	if len(collections) == 0 {
		return walkPages(ctx, opts, store.QueryDocuments, fn)
	}

	// By source: a document saved again between two collections has a new ID.
	seen := map[string]bool{}

	for _, id := range collections {
		query := func(ctx context.Context, opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
			return store.QueryDocumentsByCollectionID(ctx, id, opts)
		}

		err := walkPages(ctx, opts, query, func(doc model.PersistedDocument) error {
			source := doc.Source().String()
			if seen[source] {
				return nil
			}
			seen[source] = true

			return fn(doc)
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func walkPages(
	ctx context.Context,
	opts QueryDocumentsOptions,
	query func(ctx context.Context, opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error),
	fn func(doc model.PersistedDocument) error,
) error {
	limit, sortBy, sortOrder := walkPageSize, "source", "asc"

	opts.HeaderOnly = true
	opts.Page, opts.Limit = nil, &limit
	opts.SortBy, opts.SortOrder = &sortBy, &sortOrder
	opts.AfterSource = nil

	for {
		if err := ctx.Err(); err != nil {
			return errors.WithStack(err)
		}

		documents, _, err := query(ctx, opts)
		if err != nil {
			return errors.WithStack(err)
		}

		if len(documents) == 0 {
			return nil
		}

		// The whole page before any call to fn: a store that ignores AfterSource
		// gives the same page again and again.
		var last string

		for _, doc := range documents {
			source := doc.Source()
			if source == nil {
				return errors.Errorf("document %q has no source", doc.ID())
			}

			last = source.String()
			if opts.AfterSource != nil && last == *opts.AfterSource {
				return errors.New("the store does not support QueryDocumentsOptions.AfterSource")
			}
		}

		for _, doc := range documents {
			if err := fn(doc); err != nil {
				return err
			}
		}

		opts.AfterSource = &last
	}
}

// WalkDocuments calls fn on every stored document, or on those of some
// collections, with all their sections. As with WalkDocumentHeaders, none is
// missed. An error of fn stops it.
func WalkDocuments(ctx context.Context, store Store, collections []model.CollectionID, fn func(doc model.PersistedDocument) error) error {
	type header struct {
		id     model.DocumentID
		source *url.URL
	}

	var headers []header

	// All the headers first: fn may be slow, and would otherwise be called on
	// documents added long after the walk has started.
	err := WalkDocumentHeaders(ctx, store, collections, QueryDocumentsOptions{}, func(doc model.PersistedDocument) error {
		headers = append(headers, header{id: doc.ID(), source: doc.Source()})
		return nil
	})
	if err != nil {
		return err
	}

	for _, h := range headers {
		if err := ctx.Err(); err != nil {
			return errors.WithStack(err)
		}

		doc, err := store.GetDocumentByID(ctx, h.id)
		if errors.Is(err, ErrNotFound) {
			// Saved again meanwhile, under a new ID.
			doc, err = documentBySource(ctx, store, h.source)
		}
		if errors.Is(err, ErrNotFound) {
			// Deleted meanwhile.
			continue
		}
		if err != nil {
			return errors.Wrapf(err, "document %q", h.source)
		}

		if err := fn(doc); err != nil {
			return errors.Wrapf(err, "document %q", h.source)
		}
	}

	return nil
}

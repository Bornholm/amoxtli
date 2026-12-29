package ingest

import (
	"context"
	"log/slog"
	"net/url"

	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

// Facts extracts the facts of the documents and stores them.
type Facts struct {
	Schema     *ontology.Schema
	Store      ontology.Store
	Extractors []ontology.Extractor
}

// FactsReport tells what an extraction over several documents gave.
type FactsReport struct {
	Documents int
	Facts     int
	// Issues are the values that gave no fact.
	Issues []ontology.Issue
}

// Refresh extracts again the facts of a stored document.
func (f *Facts) Refresh(ctx context.Context, doc model.Document) (*ontology.Extraction, error) {
	extraction, err := f.extract(ctx, doc)
	if err != nil {
		return nil, err
	}

	if err := f.Store.SaveFacts(ctx, doc.Source(), extraction.Facts); err != nil {
		return nil, errors.WithStack(err)
	}

	return extraction, nil
}

func (f *Facts) extract(ctx context.Context, doc model.Document) (*ontology.Extraction, error) {
	extraction, err := ontology.Extract(ctx, f.Schema, doc, f.Extractors...)
	if err != nil {
		return nil, errors.Wrap(err, "could not extract facts")
	}

	for _, issue := range extraction.Issues {
		slog.DebugContext(ctx, "value ignored by the extraction of facts", slog.String("source", doc.Source().String()), slog.Any("error", issue.Err))
	}
	if count := len(extraction.Issues); count > 0 {
		slog.WarnContext(ctx, "some values gave no fact", slog.String("source", doc.Source().String()), slog.Int("count", count), slog.String("first", extraction.Issues[0].Err.Error()))
	}

	return extraction, nil
}

// RefreshSource extracts again the facts of the stored document with the given
// source, or returns ErrNotFound.
func (f *Facts) RefreshSource(ctx context.Context, store Store, source *url.URL) (*ontology.Extraction, error) {
	doc, err := documentBySource(ctx, store, source)
	if err != nil {
		return nil, err
	}

	return f.Refresh(ctx, doc)
}

func documentBySource(ctx context.Context, store Store, source *url.URL) (model.PersistedDocument, error) {
	// Not GetDocumentByID: it leaves out the nested sections, which the facts
	// refer to.
	limit := 1
	documents, _, err := store.QueryDocuments(ctx, QueryDocumentsOptions{MatchingSource: source, Limit: &limit})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if len(documents) == 0 {
		return nil, errors.WithStack(ErrNotFound)
	}

	return documents[0], nil
}

// Rebuild extracts again the facts of every stored document, or of those of
// some collections. The index is left alone.
func (f *Facts) Rebuild(ctx context.Context, store Store, collections ...model.CollectionID) (*FactsReport, error) {
	report := &FactsReport{}

	err := WalkDocuments(ctx, store, collections, func(doc model.PersistedDocument) error {
		extraction, err := f.Refresh(ctx, doc)
		if errors.Is(err, ErrNotFound) {
			// Deleted meanwhile.
			return nil
		}
		if err != nil {
			return err
		}

		report.Documents++
		report.Facts += len(extraction.Facts)
		report.Issues = append(report.Issues, extraction.Issues...)

		return nil
	})

	return report, err
}

// WalkDocuments calls fn on every stored document, or on those of some
// collections, with all their sections. An error of fn stops it.
func WalkDocuments(ctx context.Context, store Store, collections []model.CollectionID, fn func(doc model.PersistedDocument) error) error {
	// The sources first: a page read while documents are added or removed would
	// skip some.
	sources, err := documentSources(ctx, store, collections)
	if err != nil {
		return err
	}

	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return errors.WithStack(err)
		}

		doc, err := documentBySource(ctx, store, source)
		if errors.Is(err, ErrNotFound) {
			// Deleted meanwhile.
			continue
		}
		if err != nil {
			return errors.Wrapf(err, "document %q", source)
		}

		if err := fn(doc); err != nil {
			return errors.Wrapf(err, "document %q", source)
		}
	}

	return nil
}

func documentSources(ctx context.Context, store Store, collections []model.CollectionID) ([]*url.URL, error) {
	limit := 500
	seen := map[model.DocumentID]bool{}
	var sources []*url.URL

	visit := func(query func(opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error)) error {
		for page := 0; ; page++ {
			documents, _, err := query(QueryDocumentsOptions{Page: &page, Limit: &limit, HeaderOnly: true})
			if err != nil {
				return errors.WithStack(err)
			}
			for _, d := range documents {
				if !seen[d.ID()] {
					seen[d.ID()] = true
					sources = append(sources, d.Source())
				}
			}
			if len(documents) < limit {
				return nil
			}
		}
	}

	if len(collections) == 0 {
		err := visit(func(opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
			return store.QueryDocuments(ctx, opts)
		})
		return sources, err
	}

	for _, id := range collections {
		if err := visit(func(opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
			return store.QueryDocumentsByCollectionID(ctx, id, opts)
		}); err != nil {
			return nil, err
		}
	}

	return sources, nil
}

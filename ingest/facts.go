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

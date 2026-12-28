package ontology

import (
	"context"
	"fmt"
	"strings"

	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// Extractor reads facts from a document. It must be safe for concurrent use,
// documents are indexed in parallel.
type Extractor interface {
	// Extract calls emit for each fact of the document. The source of the facts
	// is set by the caller. An error returned by emit must be returned as is.
	//
	// To report values it could not read without failing the document, an
	// implementation returns Issues once done.
	Extract(ctx context.Context, schema *Schema, doc model.Document, emit func(Fact) error) error
}

// ExtractorFunc is a function implementing Extractor.
type ExtractorFunc func(ctx context.Context, schema *Schema, doc model.Document, emit func(Fact) error) error

// Extract implements Extractor.
func (fn ExtractorFunc) Extract(ctx context.Context, schema *Schema, doc model.Document, emit func(Fact) error) error {
	return fn(ctx, schema, doc, emit)
}

// Issue is a part of a document that gave no fact, or an incomplete one.
type Issue struct {
	Evidence Evidence
	Err      error
}

// Issues is the error of an extractor that read the whole document but skipped
// some of its values.
type Issues []Issue

// Error implements error.
func (i Issues) Error() string {
	messages := make([]string, len(i))
	for index, issue := range i {
		messages[index] = issue.Err.Error()
	}
	return fmt.Sprintf("%d extraction issue(s): %s", len(i), strings.Join(messages, "; "))
}

// Extraction is what the extractors read from a document.
type Extraction struct {
	Facts  []Fact
	Issues []Issue
}

// Extract runs the extractors on a document. Facts the schema does not allow
// are reported as issues, and those stated several times are kept once.
//
// It stores nothing: it is also how to try extractors on a corpus.
func Extract(ctx context.Context, schema *Schema, doc model.Document, extractors ...Extractor) (*Extraction, error) {
	source := doc.Source()
	if source == nil {
		return nil, errors.New("could not extract facts from a document without source")
	}

	extraction := &Extraction{}
	known := map[statement]bool{}

	emit := func(fact Fact) error {
		if err := ctx.Err(); err != nil {
			return errors.WithStack(err)
		}

		// Facts are removed with the source of their document: an extractor
		// must not be able to attach them to another one.
		fact.Evidence.Source = source

		if err := schema.Validate(fact); err != nil {
			extraction.Issues = append(extraction.Issues, Issue{Evidence: fact.Evidence, Err: err})
			return nil
		}

		if statement := fact.statement(); !known[statement] {
			known[statement] = true
			extraction.Facts = append(extraction.Facts, fact)
		}

		return nil
	}

	for _, extractor := range extractors {
		if err := ctx.Err(); err != nil {
			return nil, errors.WithStack(err)
		}

		err := extractor.Extract(ctx, schema, doc, emit)

		// Only an error made of nothing but issues is not a failure: errors.As
		// would also find them joined to a fatal one.
		if issues, ok := errors.Cause(err).(Issues); ok {
			for _, issue := range issues {
				issue.Evidence.Source = source
				extraction.Issues = append(extraction.Issues, issue)
			}
			continue
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}
	}

	return extraction, nil
}

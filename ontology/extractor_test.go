package ontology

import (
	"context"
	stderrors "errors"
	"net/url"
	"testing"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

func TestExtract(t *testing.T) {
	schema := mustSchema(t, Type("Project"), Attribute("budget", "Project", KindNumber))

	doc, err := markdown.Parse([]byte("# Doc\n"))
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	budget := func(value Value) Fact {
		return Fact{Subject: EntityRef{Type: "Project", ID: "p"}, Relation: "budget", Object: value}
	}

	extractor := ExtractorFunc(func(_ context.Context, _ *Schema, _ model.Document, emit func(Fact) error) error {
		elsewhere := budget(Number(3))
		elsewhere.Evidence.Source = &url.URL{Scheme: "file", Path: "/elsewhere.md"}

		for _, fact := range []Fact{budget(Number(1)), budget(Number(1)), budget(Text("a lot")), elsewhere} {
			if err := emit(fact); err != nil {
				return err
			}
		}

		return errors.WithStack(Issues{{Err: errors.New("unreadable cell")}})
	})

	if _, err := Extract(context.Background(), schema, doc, extractor); err == nil {
		t.Error("expected a document without source to be refused")
	}

	source := &url.URL{Scheme: "file", Path: "/doc.md"}
	doc.SetSource(source)

	extraction, err := Extract(context.Background(), schema, doc, extractor)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	if len(extraction.Facts) != 2 {
		t.Fatalf("expected 2 facts, got %+v", extraction.Facts)
	}
	for _, fact := range extraction.Facts {
		if fact.Evidence.Source != source {
			t.Errorf("expected the source of the document, got %s", fact.Evidence.Source)
		}
	}
	if len(extraction.Issues) != 2 {
		t.Errorf("expected the refused fact and the unreadable cell, got %+v", extraction.Issues)
	}

	failure := errors.New("disk on fire")
	_, err = Extract(context.Background(), schema, doc, ExtractorFunc(func(context.Context, *Schema, model.Document, func(Fact) error) error {
		return stderrors.Join(Issues{{Err: errors.New("unreadable cell")}}, failure)
	}))
	if !errors.Is(err, failure) {
		t.Errorf("expected issues not to hide a failure, got %v", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Extract(canceled, schema, doc, extractor); !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

// TestExtractKeepsTheBestEvidence checks that a fact stated by the metadata and
// by the text can be traced to the text, whatever the order of the extractors.
func TestExtractKeepsTheBestEvidence(t *testing.T) {
	schema, err := NewSchema(Type("Project"), Attribute("status", "Project", KindText))
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	doc, err := markdown.Parse([]byte("# Boreal\n"))
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	doc.SetSource(&url.URL{Scheme: "file", Path: "/boreal.md"})

	stating := func(section model.SectionID) Extractor {
		return ExtractorFunc(func(_ context.Context, _ *Schema, _ model.Document, emit func(Fact) error) error {
			return emit(Fact{
				Subject: EntityRef{Type: "Project", ID: "boreal"}, Relation: "status", Object: Text("active"),
				Evidence: Evidence{Section: section},
			})
		})
	}

	for _, order := range [][]Extractor{
		{stating(""), stating("first"), stating("second")},
		{stating("first"), stating(""), stating("second")},
	} {
		extraction, err := Extract(context.Background(), schema, doc, order...)
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		if len(extraction.Facts) != 1 || extraction.Facts[0].Evidence.Section != "first" {
			t.Errorf("unexpected facts: %+v", extraction.Facts)
		}
	}
}

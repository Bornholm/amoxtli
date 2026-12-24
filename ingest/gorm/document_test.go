package gorm

import (
	"sync"
	"testing"

	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// TestDocumentConcurrentReads walks a document from several goroutines, as the
// pipeline does when it feeds its indexes in parallel. It is meaningful under
// the race detector.
func TestDocumentConcurrentReads(t *testing.T) {
	// As loaded from the database: the sections do not reference the document.
	child := &Section{ID: "child", Start: 6, End: 11}
	parent := &Section{ID: "parent", Start: 0, End: 11, Sections: []*Section{child}}
	child.Parent = parent

	document := &wrappedDocument{&Document{
		ID:       "document",
		Content:  []byte("hello world"),
		Sections: []*Section{parent},
	}}

	expected := map[model.SectionID]string{"parent": "hello world", "child": "world"}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			visited := 0

			err := model.WalkSections(document, func(s model.Section) error {
				visited++

				content, err := s.Content()
				if err != nil {
					return errors.WithStack(err)
				}
				if string(content) != expected[s.ID()] {
					t.Errorf("section %s: unexpected content %q", s.ID(), content)
				}
				if id := s.Document().ID(); id != "document" {
					t.Errorf("section %s: unexpected document %q", s.ID(), id)
				}
				if p := s.Parent(); p != nil && p.Document().ID() != "document" {
					t.Errorf("section %s: the parent lost its document", s.ID())
				}

				return nil
			})
			if err != nil {
				t.Errorf("%+v", err)
			}
			if visited != len(expected) {
				t.Errorf("expected %d sections, got %d", len(expected), visited)
			}
		})
	}
	wg.Wait()
}

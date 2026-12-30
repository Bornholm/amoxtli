package bleve

import (
	"net/url"
	"testing"

	"github.com/blevesearch/bleve/v2"
	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/pkg/errors"
)

// Restoring over another version of a document must not leave the sections of
// that version behind.
func TestRestoreDocumentsReplaces(t *testing.T) {
	memIndex, err := bleve.NewMemOnly(IndexMapping())
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer memIndex.Close()
	idx := NewIndex(memIndex)

	for _, tc := range []struct {
		content string
		want    uint64
	}{
		{"# A\n\nintro\n\n## B\n\ntext\n\n### C\n\nzinc\n", 3},
		{"# A\n\ncopper\n", 1},
	} {
		doc, err := markdown.Parse([]byte(tc.content))
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		doc.SetSource(&url.URL{Scheme: "file", Path: "/a.md"})

		if err := idx.RestoreDocuments(t.Context(), []model.Document{doc}); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		if got, err := idx.DocCount(); err != nil || got != tc.want {
			t.Errorf("expected %d sections, got %d (%v)", tc.want, got, err)
		}
	}

	doc, err := markdown.Parse([]byte("# A\n"))
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	if err := idx.RestoreDocuments(t.Context(), []model.Document{doc}); err == nil {
		t.Error("expected an error for a document without a source")
	}
}

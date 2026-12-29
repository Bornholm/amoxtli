package ontology

import (
	"context"
	"net/url"

	"github.com/bornholm/amoxtli/model"
)

// Reader reads facts.
type Reader interface {
	// ListFacts returns the facts of a selection, always in the same order.
	ListFacts(ctx context.Context, selection Selection) ([]Fact, error)
}

// Store keeps the facts of stored documents. It must be safe for concurrent
// use.
type Store interface {
	Reader
	// SaveFacts replaces the facts of the document with the given source, which
	// must be stored. Deleting or replacing the document deletes its facts.
	SaveFacts(ctx context.Context, source *url.URL, facts []Fact) error
	// SaveDocument saves a document, replacing the one with the same source, and
	// its facts. On an error, neither is changed.
	SaveDocument(ctx context.Context, doc model.Document, facts []Fact) error
}

// Selection restricts facts. An empty field restricts nothing.
type Selection struct {
	Relations []string
	// Subjects and Objects are identifiers of entities, of any type.
	Subjects []string
	Objects  []string
	// Collections are those of the documents stating the facts.
	Collections []model.CollectionID
}

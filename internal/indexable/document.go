// Package indexable gives the documents read from a store the text they were
// first indexed with.
package indexable

import (
	"path/filepath"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/sourcecode"
	"github.com/pkg/errors"
)

// Document returns doc as an index has to read it. A store gives the sections
// of a Markdown document as they were written, while markdown.Parse renders
// them: without the images they embed, and with the columns of their tables
// aligned. Indexing the former would make the data of the images searchable,
// and miss the embeddings cache. Source code is returned untouched.
func Document(doc model.PersistedDocument) (model.PersistedDocument, error) {
	code, err := isSourceCode(doc)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if code {
		return doc, nil
	}

	return &document{doc}, nil
}

// isSourceCode tells whether sourcecode.Parse made the document. Rendering
// source code as Markdown would garble it, and the metadata saying what it is
// may have been replaced since, so its source counts too.
func isSourceCode(doc model.PersistedDocument) (bool, error) {
	content, err := doc.Content()
	if err != nil {
		return false, errors.WithStack(err)
	}

	// The root of a source file covers all of it. The one of a Markdown document
	// usually stops before the last line break, whatever its front matter says.
	roots := doc.Sections()
	if len(roots) != 1 || roots[0].Start() != 0 || roots[0].End() != len(content) {
		return false, nil
	}

	metadata := model.Metadata(doc)
	if metadata["type"] == "code" || metadata["language"] != nil {
		return true, nil
	}

	source := doc.Source()
	if source == nil {
		return false, nil
	}
	_, known := sourcecode.DefaultRegistry().Lookup(filepath.Ext(source.Path))

	return known, nil
}

type document struct {
	model.PersistedDocument
}

// Metadata implements model.WithMetadata, which embedding the interface hides.
func (d *document) Metadata() map[string]any {
	return model.Metadata(d.PersistedDocument)
}

// Sections implements model.Document.
func (d *document) Sections() []model.Section {
	return wrap(d, d.PersistedDocument.Sections())
}

type section struct {
	model.Section
	document *document
}

// Content implements model.Section.
func (s *section) Content() ([]byte, error) {
	content, err := s.Section.Content()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	rendered, err := markdown.Trim(content)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return rendered, nil
}

// Document implements model.Section.
func (s *section) Document() model.Document {
	return s.document
}

// Parent implements model.Section.
func (s *section) Parent() model.Section {
	parent := s.Section.Parent()
	if parent == nil {
		return nil
	}

	return &section{Section: parent, document: s.document}
}

// Sections implements model.Section.
func (s *section) Sections() []model.Section {
	return wrap(s.document, s.Section.Sections())
}

func wrap(d *document, sections []model.Section) []model.Section {
	wrapped := make([]model.Section, len(sections))
	for i, s := range sections {
		wrapped[i] = &section{Section: s, document: d}
	}

	return wrapped
}

var (
	_ model.PersistedDocument = &document{}
	_ model.WithMetadata      = &document{}
	_ model.Section           = &section{}
)

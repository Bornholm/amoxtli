package extract

import (
	"strings"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Document is a document read by rules. It parses the content once, when a rule
// first needs it.
type Document struct {
	model.Document

	root    ast.Node
	content []byte
}

// Metadata implements model.WithMetadata, an optional capability that embedding
// the document alone would hide.
func (d *Document) Metadata() map[string]any {
	return model.Metadata(d.Document)
}

// markdown returns the syntax tree of the document and its content.
func (d *Document) markdown() (ast.Node, []byte, error) {
	if d.root == nil {
		content, err := d.Content()
		if err != nil {
			return nil, nil, errors.WithStack(err)
		}
		d.content = content
		d.root = markdown.New().Parser().Parse(text.NewReader(content))
	}

	return d.root, d.content, nil
}

// sectionAt returns the narrowest section holding an offset of the content.
func (d *Document) sectionAt(offset int) model.SectionID {
	var narrowest model.Section

	// The callback returns no error, so neither does the walk.
	_ = model.WalkSections(d, func(s model.Section) error {
		if s.Start() <= offset && offset < s.End() &&
			(narrowest == nil || s.End()-s.Start() <= narrowest.End()-narrowest.Start()) {
			narrowest = s
		}
		return nil
	})

	if narrowest == nil {
		return ""
	}

	return narrowest.ID()
}

// Record is what a rule reads its subject and values from: a whole document, or
// a part of it found by a Scope.
type Record struct {
	document   *Document
	fields     map[string]Match
	start, end int
}

// NewRecord returns a record of a document, with its named fields and the
// passage it comes from, for the scopes defined by an application.
func NewRecord(document *Document, fields map[string]Match, start, end int) *Record {
	record := &Record{document: document, fields: make(map[string]Match, len(fields)), start: start, end: end}
	for name, match := range fields {
		record.fields[ontology.Slug(name)] = match
	}
	return record
}

// Document returns the document the record comes from.
func (r *Record) Document() *Document {
	return r.document
}

// Field returns a field of the record.
func (r *Record) Field(name string) (Match, bool) {
	match, exists := r.fields[ontology.Slug(name)]
	return match, exists
}

// Match is a text found in a document.
type Match struct {
	Text string
	// Start and End delimit the passage in the content of the document, both
	// zero when the text does not come from it.
	Start int
	End   int
}

// newMatch trims the text and collapses its spaces.
func newMatch(text string, start, end int) Match {
	return Match{Text: strings.Join(strings.Fields(text), " "), Start: start, End: end}
}

// nodeMatch returns the text of a node as displayed, and where it is.
func nodeMatch(node ast.Node, content []byte) Match {
	start, end := nodeRange(node)
	return newMatch(displayedText(node, content), start, end)
}

// displayedText returns the text of a node as a reader sees it: without the
// markdown syntax, nor what is struck through, which the author withdrew.
func displayedText(node ast.Node, content []byte) string {
	var b strings.Builder

	// The callback returns no error, so neither does the walk.
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if n.Type() == ast.TypeBlock {
				b.WriteByte(' ')
			}
			return ast.WalkContinue, nil
		}

		switch n := n.(type) {
		case *ast.Text:
			value := n.Segment.Value(content)
			if _, isCode := n.Parent().(*ast.CodeSpan); !isCode {
				value = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(value)))
			}
			b.Write(value)
			if n.SoftLineBreak() || n.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(n.Value)
		case *ast.AutoLink:
			b.Write(n.Label(content))
		case *ast.RawHTML:
			b.WriteByte(' ')
		case *ast.Image, *extast.Strikethrough:
			return ast.WalkSkipChildren, nil
		}

		return ast.WalkContinue, nil
	})

	return b.String()
}

// nodeRange returns the passage a block covers in the content.
func nodeRange(node ast.Node) (start, end int) {
	// The callback returns no error, so neither does the walk.
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || n.Type() != ast.TypeBlock {
			return ast.WalkContinue, nil
		}

		for i := range n.Lines().Len() {
			line := n.Lines().At(i)
			if start == end || line.Start < start {
				start = line.Start
			}
			end = max(end, line.Stop)
		}

		return ast.WalkContinue, nil
	})

	return start, end
}

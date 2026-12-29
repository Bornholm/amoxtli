package extract

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/bornholm/amoxtli/internal/filternorm"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
	"github.com/yuin/goldmark/ast"
)

// Selector finds texts in a record. Finding nothing is not an error.
type Selector interface {
	Select(record *Record) ([]Match, error)
}

// MetadataSelector selects a metadata of the document.
type MetadataSelector struct {
	Key string
}

// Metadata selects a metadata of the document: its front matter, or what was
// given when indexing it. A list gives one text for each element. A key written
// in another case is read when the exact one is missing.
func Metadata(key string) MetadataSelector {
	return MetadataSelector{Key: key}
}

// Select implements Selector.
func (s MetadataSelector) Select(record *Record) ([]Match, error) {
	metadata := model.Metadata(record.Document())

	value, exists := metadata[s.Key]
	if !exists {
		// The first in order, for two of them not to be chosen at random.
		found := ""
		for key := range metadata {
			if strings.EqualFold(key, s.Key) && (!exists || key < found) {
				found, exists = key, true
			}
		}
		value = metadata[found]
	}
	if !exists {
		return nil, nil
	}

	values, isList := filternorm.Elements(value)
	if !isList {
		values = []any{value}
	}

	var matches []Match
	for _, value := range values {
		// As the stores keep it, for facts not to change when they are
		// extracted again from a stored document.
		value = filternorm.Value(value)

		// Not fmt for the numbers: it would write 1e+06.
		text := ""
		if number, ok := filternorm.Float(value); ok {
			text = strconv.FormatFloat(number, 'f', -1, 64)
		} else if value != nil {
			text = fmt.Sprint(value)
		}
		matches = appendMatch(matches, newMatch(text, 0, 0))
	}

	return matches, nil
}

// HeadingSelector selects headings.
type HeadingSelector struct {
	Level int
}

// Heading selects the headings of a level, 1 being the main one. Those quoted
// or nested in a list are not headings of the document.
func Heading(level int) HeadingSelector {
	return HeadingSelector{Level: level}
}

// Validate implements Validator.
func (s HeadingSelector) Validate() error {
	if s.Level < 1 || s.Level > 6 {
		return errors.Errorf("heading level %d (expected 1 to 6)", s.Level)
	}
	return nil
}

// Select implements Selector.
func (s HeadingSelector) Select(record *Record) ([]Match, error) {
	root, content, err := record.Document().markdown()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var matches []Match
	for node := root.FirstChild(); node != nil; node = node.NextSibling() {
		if heading, ok := node.(*ast.Heading); ok && heading.Level == s.Level {
			matches = appendMatch(matches, nodeMatch(heading, content))
		}
	}

	return matches, nil
}

// ListSelector selects the items of the lists under a heading.
type ListSelector struct {
	Titles []string
}

// ListUnder selects the items of the lists found under a heading with one of the
// given titles, up to the next heading. The text of an item includes that of
// the lists nested in it. A quoted heading or list is ignored.
func ListUnder(titles ...string) ListSelector {
	return ListSelector{Titles: titles}
}

// Validate implements Validator.
func (s ListSelector) Validate() error {
	if len(s.Titles) == 0 {
		return errors.New("list: no title")
	}
	for _, title := range s.Titles {
		if ontology.Slug(title) == "" {
			return errors.Errorf("list: title %q holds neither letter nor digit", title)
		}
	}
	return nil
}

// Select implements Selector.
func (s ListSelector) Select(record *Record) ([]Match, error) {
	root, content, err := record.Document().markdown()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var matches []Match
	under := false

	for node := root.FirstChild(); node != nil; node = node.NextSibling() {
		switch node := node.(type) {
		case *ast.Heading:
			title := ontology.Slug(nodeMatch(node, content).Text)
			under = slices.ContainsFunc(s.Titles, func(t string) bool { return ontology.Slug(t) == title })
		case *ast.List:
			for item := node.FirstChild(); under && item != nil; item = item.NextSibling() {
				matches = appendMatch(matches, nodeMatch(item, content))
			}
		}
	}

	return matches, nil
}

// FieldSelector selects a field of the record.
type FieldSelector struct {
	Name string
}

// Field selects a field of the record: the cell of a column with Rows, a named
// group with Matches.
func Field(name string) FieldSelector {
	return FieldSelector{Name: name}
}

// Validate implements Validator.
func (s FieldSelector) Validate() error {
	if ontology.Slug(s.Name) == "" {
		return errors.Errorf("field %q holds neither letter nor digit", s.Name)
	}
	return nil
}

// Select implements Selector.
func (s FieldSelector) Select(record *Record) ([]Match, error) {
	match, _ := record.Field(s.Name)
	return appendMatch(nil, match), nil
}

// PathSelector selects a part of the path of the source.
type PathSelector struct {
	Pattern string
}

// SourcePath selects what a regular expression finds in the path of the source:
// its first group, or the whole match when it has none.
func SourcePath(pattern string) PathSelector {
	return PathSelector{Pattern: pattern}
}

// Validate implements Validator.
func (s PathSelector) Validate() error {
	_, err := compile(s.Pattern)
	return err
}

// Select implements Selector.
func (s PathSelector) Select(record *Record) ([]Match, error) {
	expression, err := compile(s.Pattern)
	if err != nil {
		return nil, err
	}

	source := record.Document().Source()
	if source == nil {
		return nil, nil
	}

	groups := expression.FindStringSubmatch(source.Path)
	if groups == nil {
		return nil, nil
	}

	return appendMatch(nil, newMatch(groups[min(1, len(groups)-1)], 0, 0)), nil
}

// SourceSelector selects the source of the document.
type SourceSelector struct{}

// Source selects the URL of the document, which identifies it when titles do
// not. Links gives the same one for a link to the document.
func Source() SourceSelector {
	return SourceSelector{}
}

// Select implements Selector.
func (SourceSelector) Select(record *Record) ([]Match, error) {
	source := record.Document().Source()
	if source == nil {
		return nil, nil
	}
	return appendMatch(nil, newMatch(source.String(), 0, 0)), nil
}

// LinkSelector selects the links to other documents.
type LinkSelector struct{}

// Links selects the URLs of the links to other documents of the same site, or
// of the file system, without their fragment. Images are not links.
func Links() LinkSelector {
	return LinkSelector{}
}

// Select implements Selector.
func (LinkSelector) Select(record *Record) ([]Match, error) {
	source := record.Document().Source()
	if source == nil {
		return nil, nil
	}

	root, _, err := record.Document().markdown()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var matches []Match

	err = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		link, ok := n.(*ast.Link)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}

		// A malformed link leads nowhere.
		reference, err := url.Parse(string(link.Destination))
		if err != nil {
			return ast.WalkContinue, nil
		}

		target := source.ResolveReference(reference)
		target.Fragment, target.RawFragment = "", ""
		if target.Scheme != source.Scheme || target.Host != source.Host || target.String() == source.String() {
			return ast.WalkContinue, nil
		}

		// Links are inline: the passage is that of the block around them.
		block := n.Parent()
		for block.Type() != ast.TypeBlock {
			block = block.Parent()
		}
		start, end := nodeRange(block)
		matches = appendMatch(matches, newMatch(target.String(), start, end))

		return ast.WalkContinue, nil
	})

	return matches, errors.WithStack(err)
}

// ConstSelector selects fixed texts.
type ConstSelector struct {
	Texts []string
}

// Const selects fixed texts, for what the documents leave unsaid.
func Const(texts ...string) ConstSelector {
	return ConstSelector{Texts: texts}
}

// Select implements Selector.
func (s ConstSelector) Select(*Record) ([]Match, error) {
	var matches []Match
	for _, text := range s.Texts {
		matches = appendMatch(matches, newMatch(text, 0, 0))
	}
	return matches, nil
}

// FirstSelector selects a single text among several selectors.
type FirstSelector struct {
	Selectors []Selector
}

// First selects the first text found by the first selector finding one.
func First(selectors ...Selector) FirstSelector {
	return FirstSelector{Selectors: selectors}
}

// Validate implements Validator.
func (s FirstSelector) Validate() error {
	return validateAll("first", s.Selectors)
}

// Select implements Selector.
func (s FirstSelector) Select(record *Record) ([]Match, error) {
	for _, selector := range s.Selectors {
		matches, err := selector.Select(record)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		if len(matches) > 0 {
			return matches[:1], nil
		}
	}
	return nil, nil
}

// SplitSelector splits the texts of another selector.
type SplitSelector struct {
	Selector   Selector
	Separators []string
}

// Split splits each text of a selector at any of the separators.
func Split(selector Selector, separators ...string) SplitSelector {
	return SplitSelector{Selector: selector, Separators: separators}
}

// Validate implements Validator.
func (s SplitSelector) Validate() error {
	if len(s.Separators) == 0 || slices.Contains(s.Separators, "") {
		return errors.New("split: missing or empty separator")
	}
	return validateAll("split", []Selector{s.Selector})
}

// Select implements Selector.
func (s SplitSelector) Select(record *Record) ([]Match, error) {
	matches, err := s.Selector.Select(record)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// The longest first: a separator may contain another one.
	separators := slices.SortedStableFunc(slices.Values(s.Separators), func(a, b string) int {
		return cmp.Compare(len(b), len(a))
	})

	for _, separator := range separators {
		var pieces []Match
		for _, match := range matches {
			for piece := range strings.SplitSeq(match.Text, separator) {
				pieces = appendMatch(pieces, newMatch(piece, match.Start, match.End))
			}
		}
		matches = pieces
	}

	return matches, nil
}

func validateAll(name string, selectors []Selector) error {
	if len(selectors) == 0 {
		return errors.Errorf("%s: no selector", name)
	}
	for _, selector := range selectors {
		if selector == nil {
			return errors.Errorf("%s: nil selector", name)
		}
		if err := validatePart(selector); err != nil {
			return errors.Wrap(err, name)
		}
	}
	return nil
}

// appendMatch appends a match unless it is empty.
func appendMatch(matches []Match, match Match) []Match {
	if match.Text == "" {
		return matches
	}
	return append(matches, match)
}

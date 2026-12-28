package extract

import (
	"regexp"
	"slices"
	"sync"

	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
)

// Scope splits a document in records.
type Scope interface {
	Records(doc *Document) ([]*Record, error)
}

// RowScope gives a record for each row of the tables with some columns.
type RowScope struct {
	Columns []string
}

// Rows returns the scope of the rows of the tables holding all the given
// columns. The fields of a record are all the cells of its row, by the title of
// their column.
func Rows(columns ...string) RowScope {
	return RowScope{Columns: columns}
}

// Validate implements Validator.
func (s RowScope) Validate() error {
	if len(s.Columns) == 0 {
		return errors.New("rows: no column to recognize the tables by")
	}
	for _, column := range s.Columns {
		if ontology.Slug(column) == "" {
			return errors.Errorf("rows: column %q holds neither letter nor digit", column)
		}
	}
	return nil
}

// Records implements Scope.
func (s RowScope) Records(doc *Document) ([]*Record, error) {
	root, content, err := doc.markdown()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var records []*Record

	err = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		table, ok := n.(*extast.Table)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}

		var titles []string
		for row := table.FirstChild(); row != nil; row = row.NextSibling() {
			if _, isHeader := row.(*extast.TableHeader); isHeader {
				for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
					titles = append(titles, ontology.Slug(nodeMatch(cell, content).Text))
				}
				if !s.recognizes(titles) {
					return ast.WalkSkipChildren, nil
				}
				continue
			}

			fields := map[string]Match{}
			column := 0
			for cell := row.FirstChild(); cell != nil && column < len(titles); cell = cell.NextSibling() {
				// Of two columns with the same title, the first one wins.
				if _, exists := fields[titles[column]]; !exists {
					fields[titles[column]] = nodeMatch(cell, content)
				}
				column++
			}

			start, end := nodeRange(row)
			records = append(records, NewRecord(doc, fields, start, end))
		}

		return ast.WalkSkipChildren, nil
	})

	return records, errors.WithStack(err)
}

func (s RowScope) recognizes(titles []string) bool {
	return !slices.ContainsFunc(s.Columns, func(column string) bool {
		return !slices.Contains(titles, ontology.Slug(column))
	})
}

// PatternScope gives a record for each match of a regular expression.
type PatternScope struct {
	Pattern string
}

// Matches returns the scope of the matches of a regular expression in the
// paragraphs, list items and headings. The fields of a record are the named
// groups: `dropped (?P<software>\w+) in (?P<year>\d{4})`.
//
// The expression reads the text as displayed, line breaks being spaces, not the
// markdown source. Tables are left to Rows.
func Matches(pattern string) PatternScope {
	return PatternScope{Pattern: pattern}
}

// Validate implements Validator.
func (s PatternScope) Validate() error {
	expression, err := compile(s.Pattern)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(expression.SubexpNames(), func(name string) bool { return name != "" }) {
		return errors.Errorf("pattern %q has no named group", s.Pattern)
	}
	return nil
}

// Records implements Scope.
func (s PatternScope) Records(doc *Document) ([]*Record, error) {
	expression, err := compile(s.Pattern)
	if err != nil {
		return nil, err
	}

	root, content, err := doc.markdown()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var records []*Record

	err = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}

		switch n.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading:
		default:
			return ast.WalkContinue, nil
		}

		block := nodeMatch(n, content)

		for _, groups := range expression.FindAllStringSubmatch(block.Text, -1) {
			fields := map[string]Match{}
			for i, name := range expression.SubexpNames() {
				// The passage is the whole block: a displayed text has no exact
				// position in the source.
				if name != "" && groups[i] != "" {
					fields[name] = newMatch(groups[i], block.Start, block.End)
				}
			}
			records = append(records, NewRecord(doc, fields, block.Start, block.End))
		}

		return ast.WalkSkipChildren, nil
	})

	return records, errors.WithStack(err)
}

// expressions caches the compiled expressions of the rules, whose number is
// bounded by the configuration.
var expressions sync.Map

func compile(pattern string) (*regexp.Regexp, error) {
	if cached, exists := expressions.Load(pattern); exists {
		return cached.(*regexp.Regexp), nil
	}

	expression, err := regexp.Compile(pattern)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	expressions.Store(pattern, expression)

	return expression, nil
}

package extract

import (
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
)

// Structure is what the selectors and scopes of this package could read in a
// document, to find out which rules a corpus calls for.
type Structure struct {
	// Metadata holds the texts Metadata selects, by key.
	Metadata map[string][]string
	// Title is the first heading of level 1, if any.
	Title  string
	Lists  []List
	Tables []Table
}

// List is what ListUnder selects under a heading.
type List struct {
	Title string
	Items []string
}

// Table is what Rows reads in a table.
type Table struct {
	Columns []string
	Rows    [][]string
}

// ReadStructure returns the structure of a document.
func ReadStructure(doc model.Document) (*Structure, error) {
	view := &Document{Document: doc}
	record := NewRecord(view, nil, 0, 0)

	structure := &Structure{Metadata: map[string][]string{}}

	for key := range model.Metadata(doc) {
		matches, err := Metadata(key).Select(record)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		for _, match := range matches {
			structure.Metadata[key] = append(structure.Metadata[key], match.Text)
		}
	}

	root, content, err := view.markdown()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	title := ""
	for node := root.FirstChild(); node != nil; node = node.NextSibling() {
		switch node := node.(type) {
		case *ast.Heading:
			title = nodeMatch(node, content).Text
			if node.Level == 1 && structure.Title == "" {
				structure.Title = title
			}
		case *ast.List:
			if ontology.Slug(title) == "" {
				continue
			}
			list := List{Title: title}
			for item := node.FirstChild(); item != nil; item = item.NextSibling() {
				list.Items = append(list.Items, nodeMatch(item, content).Text)
			}
			structure.Lists = append(structure.Lists, list)
		}
	}

	err = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		node, ok := n.(*extast.Table)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}

		table := Table{}
		for row := node.FirstChild(); row != nil; row = row.NextSibling() {
			var cells []string
			for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
				cells = append(cells, nodeMatch(cell, content).Text)
			}
			if _, isHeader := row.(*extast.TableHeader); isHeader {
				table.Columns = cells
			} else {
				table.Rows = append(table.Rows, cells)
			}
		}
		structure.Tables = append(structure.Tables, table)

		return ast.WalkSkipChildren, nil
	})

	return structure, errors.WithStack(err)
}

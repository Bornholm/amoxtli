package native

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxCellRunes is the longest cell a table keeps. Past it, the table is
	// there for the layout, and its cells are read as paragraphs.
	maxCellRunes = 500
	// maxColumns is the widest table kept as one. Every row takes the width of
	// the widest: without a bound, a small file makes gigabytes.
	maxColumns = 64
)

// paragraph is a paragraph being read.
type paragraph struct {
	text strings.Builder
	// level is the one of a heading, 0 for a text, and list the depth in the
	// lists, 0 outside of them.
	level, list int
	ignored     bool
}

// table is a table being read.
type table struct {
	rows [][][]string
	row  [][]string
	cell []string
	// span is how many columns the current cell takes, 0 for one.
	span int
}

// textWriter turns the paragraphs and tables of a document into Markdown.
type textWriter struct {
	ctx context.Context
	out strings.Builder
	// open are the paragraphs being read: a text box or a note sits inside
	// another one. What it holds comes after that one.
	open  []*paragraph
	after []*paragraph
	// tables are the tables being read, one inside the other.
	tables []*table
	size   int
	inList bool
}

func (w *textWriter) current() *paragraph {
	if len(w.open) == 0 {
		return nil
	}

	return w.open[len(w.open)-1]
}

func (w *textWriter) begin(p *paragraph) { w.open = append(w.open, p) }

func (w *textWriter) write(text string) {
	if p := w.current(); p != nil {
		p.text.WriteString(text)
		w.size += len(text)
	}
}

// finish ends the current paragraph.
func (w *textWriter) finish() {
	p := w.current()
	if p == nil {
		return
	}
	w.open = w.open[:len(w.open)-1]
	if len(w.open) > 0 {
		w.after = append(w.after, p)

		return
	}

	w.put(p)
	after := w.after
	w.after = nil
	for _, p := range after {
		w.put(p)
	}
}

func (w *textWriter) put(p *paragraph) {
	text := strings.Join(strings.FieldsFunc(p.text.String(), unicode.IsSpace), " ")
	if text == "" || p.ignored {
		return
	}
	if len(w.tables) > 0 {
		t := w.tables[len(w.tables)-1]
		t.cell = append(t.cell, text)

		return
	}

	if w.inList && (p.list == 0 || p.level > 0) {
		w.out.WriteString("\n")
	}
	w.inList = false

	switch {
	case p.level > 0:
		w.out.WriteString(strings.Repeat("#", min(p.level, 6)) + " " + text + "\n\n")
	case p.list > 0:
		w.out.WriteString(strings.Repeat("  ", min(p.list, 6)-1) + "- " + text + "\n")
		w.inList = true
	default:
		w.out.WriteString(prose(text) + "\n\n")
	}
}

func (w *textWriter) beginTable() { w.tables = append(w.tables, &table{}) }

func (w *textWriter) endCell() {
	if len(w.tables) > 0 {
		t := w.tables[len(w.tables)-1]
		t.row, t.cell = append(t.row, t.cell), nil
		// The cells after a wide one stay in their column.
		for ; t.span > 1; t.span-- {
			t.row = append(t.row, nil)
		}
		t.span = 0
	}
}

func (w *textWriter) endRow() {
	if len(w.tables) == 0 {
		return
	}
	t := w.tables[len(w.tables)-1]
	if slices.ContainsFunc(t.row, func(cell []string) bool { return len(cell) > 0 }) {
		t.rows = append(t.rows, t.row)
	}
	t.row = nil
}

func (w *textWriter) endTable() {
	if len(w.tables) == 0 {
		return
	}
	t := w.tables[len(w.tables)-1]
	w.tables = w.tables[:len(w.tables)-1]

	// The text of a table inside another one goes to its cell.
	if len(w.tables) > 0 {
		outer := w.tables[len(w.tables)-1]
		for _, row := range t.rows {
			for _, cell := range row {
				outer.cell = append(outer.cell, cell...)
			}
		}

		return
	}

	columns, layout := 0, false
	for _, row := range t.rows {
		columns = max(columns, len(row))
		for _, cell := range row {
			layout = layout || utf8.RuneCountInString(strings.Join(cell, " ")) > maxCellRunes
		}
	}
	if w.inList {
		w.out.WriteString("\n")
		w.inList = false
	}

	if layout || columns < 2 || columns > maxColumns {
		for _, row := range t.rows {
			for _, cell := range row {
				for _, text := range cell {
					w.out.WriteString(prose(text) + "\n\n")
				}
			}
		}

		return
	}

	for i, row := range t.rows {
		w.out.WriteString("|")
		for column := range columns {
			text := ""
			if column < len(row) {
				text = strings.ReplaceAll(strings.Join(row[column], " "), "|", `\|`)
			}
			w.out.WriteString(" " + text + " |")
		}
		w.out.WriteString("\n")
		if i == 0 {
			w.out.WriteString("|" + strings.Repeat(" --- |", columns) + "\n")
		}
	}
	w.out.WriteString("\n")
}

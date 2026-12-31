package native

import (
	"bytes"
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// The properties of an old Word file this reader knows.
const (
	docDeleted    = 0x0800 // text that tracked changes removed
	docInTable    = 0x2416
	docEndOfRow   = 0x2417
	docLevel      = 0x2640 // the level of a heading, 9 for a text
	docListLevel  = 0x260a
	docList       = 0x460b
	docDefTable   = 0xd608
	docPageSize   = 512
	docMaxStyles  = 0x0fff
	docStyleTitle = 62
	docFirstTOC   = 19
	docLastTOC    = 27
)

// readWord reads the text of a document of Word 97 to 2003: its headings,
// paragraphs, lists, tables and notes. It leaves out the headers and footers, the
// table of contents, the comments and the text that tracked changes removed.
func readWord(ctx context.Context, data []byte) (string, error) {
	// Some programs give the name .doc to anything.
	if !bytes.HasPrefix(data, compoundMagic) {
		return "", unreadable("not a Word 97-2003 document")
	}

	streams, err := compound(data, "WordDocument", "0Table", "1Table")
	if err != nil {
		return "", err
	}
	w := &textWriter{ctx: ctx}
	if err := documentFault(ctx, readDOC(streams["WordDocument"], streams["0Table"], streams["1Table"], w)); err != nil {
		return "", err
	}

	return strings.TrimSpace(w.out.String()) + "\n", nil
}

// readDOC reads the streams of a document. The text is in pieces, that the
// table stream puts in order. The properties of a paragraph or of some
// characters are found by where they are in the main stream.
func readDOC(main, table0, table1 []byte, w *textWriter) error {
	flags := u16(main, 0x0a)
	switch {
	case u16(main, 0) != 0xa5ec && u16(main, 0) != 0xa5dc:
		return unreadable("broken file")
	case flags&0x0100 != 0:
		return unreadable("protected by a password")
	case u16(main, 2) < 0x00c1:
		return unreadable("format too old")
	}
	table := table0
	if flags&0x0200 != 0 {
		table = table1
	}
	// at returns one of the parts of the table stream.
	at := func(offset int) []byte { return span(table, u32(main, offset), u32(main, offset+4)) }

	// A document read in part would look whole: it is refused.
	pieces, ok := docPieces(at(0x01a2), len(main))
	if !ok {
		return unreadable("broken file")
	}
	length := 0
	for at := 0x4c; at <= 0x64; at += 4 {
		length += u32(main, at)
	}
	if pieces[len(pieces)-1].to < length {
		return unreadable("broken file")
	}
	d := &doc{
		main:       main,
		styles:     docStyles(at(0x00a2)),
		paragraphs: docRuns(main, at(0x0102), 13),
		characters: docRuns(main, at(0x00fa), 1),
		w:          w,
	}

	// The parts of the text follow one another: the document, its footnotes,
	// headers, macros, comments, endnotes, and the text boxes.
	from := 0
	for _, part := range []struct {
		length int
		kept   bool
	}{
		{u32(main, 0x4c), true}, {u32(main, 0x50), true}, {u32(main, 0x54), false}, {u32(main, 0x58), false},
		{u32(main, 0x5c), false}, {u32(main, 0x60), true}, {u32(main, 0x64), true},
	} {
		if part.kept {
			if err := d.read(pieces, from, from+part.length); err != nil {
				return err
			}
		}
		from += part.length
	}

	return nil
}

// docPiece is some text that is in one place of the main stream.
type docPiece struct {
	// from and to count the characters of the document.
	from, to int
	offset   int
	// size is how many bytes a character takes.
	size int
}

// docPieces reads where the text is, up to a limit in the main stream. The
// pieces follow one another without a gap. Each character has a place of its
// own, so there are no more of them than there are bytes.
func docPieces(b []byte, limit int) (pieces []docPiece, ok bool) {
	// Some properties come before the pieces.
	at := 0
	for u8(b, at) == 1 {
		at += 3 + u16(b, at+1)
	}
	if u8(b, at) != 2 {
		return nil, false
	}
	list := span(b, at+5, u32(b, at+1))
	n := (len(list) - 4) / 12

	last := 0
	for i := range max(n, 0) {
		p := docPiece{from: u32(list, 4*i), to: u32(list, 4*i+4), size: 2}
		p.offset = u32(list, 4*(n+1)+8*i+2)
		if p.offset&0x40000000 != 0 {
			p.offset, p.size = (p.offset&0x3fffffff)/2, 1
		}
		if p.from != last || p.to < p.from || p.to > limit || p.offset+(p.to-p.from)*p.size > limit {
			return nil, false
		}
		last = p.to
		pieces = append(pieces, p)
	}

	return pieces, len(pieces) > 0
}

// docRun is what applies to a part of the main stream.
type docRun struct {
	from, to   int
	properties []byte
}

// docRuns reads the properties of the paragraphs, or of the characters: only
// the size of an entry changes. They are in pages of 512 bytes.
func docRuns(main, index []byte, entry int) []docRun {
	var runs []docRun
	n := min((len(index)-4)/8, len(main)/docPageSize)
	for i := range max(n, 0) {
		page := span(main, (u32(index, 4*(n+1)+4*i)&0x3fffff)*docPageSize, docPageSize)
		if len(page) < docPageSize {
			continue
		}
		count := u8(page, docPageSize-1)
		if 4*(count+1)+entry*count >= docPageSize {
			continue
		}
		for j := range count {
			run := docRun{from: u32(page, 4*j), to: u32(page, 4*j+4)}
			// Zero is for no property at all.
			if at := 2 * u8(page, 4*(count+1)+entry*j); at > 0 {
				size, start := u8(page, at), at+1
				if entry > 1 {
					if size = 2*size - 1; size < 0 {
						size, start = 2*u8(page, at+1), at+2
					}
				}
				run.properties = span(page, start, size)
			}
			runs = append(runs, run)
		}
	}
	slices.SortStableFunc(runs, func(a, b docRun) int { return cmp.Compare(a.from, b.from) })

	return runs
}

// runAt finds what applies to a byte of the main stream.
func runAt(runs []docRun, offset int) (docRun, bool) {
	i, exact := slices.BinarySearchFunc(runs, offset, func(r docRun, offset int) int { return cmp.Compare(r.from, offset) })
	if !exact {
		i--
	}
	if i < 0 || offset >= runs[i].to {
		return docRun{}, false
	}

	return runs[i], true
}

// docProperties gives each property of a list to a function, with where its
// value starts.
func docProperties(b []byte, each func(code int, value []byte)) {
	for at := 0; at+2 < len(b); {
		code := u16(b, at)
		at += 2
		size := 0
		switch code >> 13 {
		case 0, 1:
			size = 1
		case 2, 4, 5:
			size = 2
		case 3:
			size = 4
		case 7:
			size = 3
		case 6:
			size = 1 + u8(b, at)
			if code == docDefTable {
				size = 1 + u16(b, at)
			}
		}
		each(code, span(b, at, size))
		at += size
	}
}

// docStyle is what a style says of its paragraphs.
type docStyle struct {
	level    int
	list     bool
	contents bool
}

// docStyles reads the styles. The headings and the tables of contents have a
// number that is the same in every language.
func docStyles(b []byte) []docStyle {
	header := 2 + u16(b, 0)
	count, fixed := min(u16(b, 2), docMaxStyles), u16(b, 4)

	styles := make([]docStyle, count)
	parents := make([]int, count)
	known := make([]bool, count)
	at := header
	for i := range styles {
		size := u16(b, at)
		std := span(b, at+2, size)
		at += 2 + size
		parents[i] = docMaxStyles
		// Only the styles of paragraphs.
		if len(std) == 0 || u16(std, 2)&0xf != 1 {
			continue
		}
		parents[i] = u16(std, 2) >> 4

		switch id := u16(std, 0) & 0xfff; {
		case id >= 1 && id <= 9:
			styles[i].level, known[i] = id, true
		case id == docStyleTitle:
			styles[i].level, known[i] = 1, true
		case id >= docFirstTOC && id <= docLastTOC:
			styles[i].contents = true
		}

		// The properties come after the name, that ends with a zero.
		properties := fixed + 2 + 2*u16(std, fixed) + 2
		docProperties(span(std, properties+4, u16(std, properties)-2), func(code int, value []byte) {
			switch code {
			case docLevel:
				styles[i].level, known[i] = outlineOf(value), true
			case docList:
				styles[i].list = u16(value, 0) != 0
			}
		})
	}

	// A style takes the level of the one it is based on.
	for i := range styles {
		for parent, steps := parents[i], 0; parent < count && steps < 20; parent, steps = parents[parent], steps+1 {
			styles[i].contents = styles[i].contents || styles[parent].contents
			styles[i].list = styles[i].list || styles[parent].list
			if !known[i] && known[parent] {
				styles[i].level, known[i] = styles[parent].level, true
			}
		}
	}

	return styles
}

func outlineOf(value []byte) int {
	if level := u8(value, 0); level < 9 {
		return level + 1
	}

	return 0
}

type doc struct {
	main       []byte
	styles     []docStyle
	paragraphs []docRun
	characters []docRun
	w          *textWriter
	// text is the paragraph being read, and fields the fields open in it: true
	// in their code, false in their result.
	text   []uint16
	fields []bool
}

// paragraph says what the paragraph that ends at an offset is.
func (d *doc) paragraph(offset int) (p *paragraph, inTable, endOfRow bool) {
	p = &paragraph{}
	run, ok := runAt(d.paragraphs, offset)
	if !ok || len(run.properties) < 2 {
		return p, false, false
	}

	var style docStyle
	if i := u16(run.properties, 0); i < len(d.styles) {
		style = d.styles[i]
	}
	p.level, p.ignored = style.level, style.contents
	list, depth := style.list, 0
	docProperties(run.properties[2:], func(code int, value []byte) {
		switch code {
		case docInTable:
			inTable = u8(value, 0) != 0
		case docEndOfRow:
			endOfRow = u8(value, 0) != 0
		case docLevel:
			p.level = outlineOf(value)
		case docListLevel:
			depth = min(u8(value, 0), 8)
		case docList:
			list = u16(value, 0) != 0
		}
	})
	if list {
		p.list = depth + 1
	}

	return p, inTable, endOfRow
}

func (d *doc) deleted(offset int) (removed bool, until int) {
	run, ok := runAt(d.characters, offset)
	if !ok {
		return false, offset
	}
	docProperties(run.properties, func(code int, value []byte) {
		if code == docDeleted {
			removed = u8(value, 0) != 0
		}
	})

	return removed, run.to
}

// read reads the characters from one to another.
func (d *doc) read(pieces []docPiece, from, to int) error {
	d.text, d.fields = nil, nil
	inTable := false

	for _, piece := range pieces {
		start, end := max(piece.from, from), min(piece.to, to)
		if start >= end {
			continue
		}
		offset := piece.offset + (start-piece.from)*piece.size
		// The size written in a broken file may be anything.
		text := span(d.main, offset, (end-start)*piece.size)
		if piece.size == 1 {
			text = widened(text)
		}

		removed, until := false, -1
		for i := 0; i+1 < len(text); i += 2 {
			if i%8192 == 0 && d.w.ctx.Err() != nil {
				return errors.WithStack(d.w.ctx.Err())
			}
			if d.w.size+len(d.text) > maxTextBytes {
				return errTooMuchText
			}

			where := offset + i/2*piece.size
			if where >= until {
				removed, until = d.deleted(where)
			}
			switch c := uint16(u16(text, i)); c {
			case 0x07, 0x0c, 0x0d:
				inTable = d.end(c, where, inTable)
			default:
				if !removed {
					d.character(c)
				}
			}
		}
	}

	// A text without its last mark.
	if len(d.text) > 0 {
		d.put(&paragraph{})
	}
	if inTable {
		d.w.endRow()
		d.w.endTable()
	}
	if d.w.size > maxTextBytes {
		return errTooMuchText
	}

	return nil
}

// widened turns the bytes of a text in the encoding of Windows into UTF-16.
func widened(b []byte) []byte {
	out := make([]byte, 0, 2*len(b))
	for _, r := range narrow(b) {
		out = append(out, byte(r), byte(r>>8))
	}

	return out
}

func (d *doc) character(c uint16) {
	switch c {
	case 0x13:
		d.fields = append(d.fields, true)

		return
	case 0x14:
		if n := len(d.fields); n > 0 {
			d.fields[n-1] = false
		}

		return
	case 0x15:
		if n := len(d.fields); n > 0 {
			d.fields = d.fields[:n-1]
		}

		return
	}
	// The code of a field, such as the address of a link.
	if slices.Contains(d.fields, true) {
		return
	}

	switch {
	case c == 0x1e:
		d.text = append(d.text, '-')
	case c == 0x09 || c == 0x0b || c == 0x0e:
		d.text = append(d.text, ' ')
	case c >= 0x20:
		d.text = append(d.text, c)
	}
}

// end ends a paragraph, a cell or a row, and tells whether a table is open.
func (d *doc) end(mark uint16, offset int, open bool) bool {
	p, inTable, endOfRow := d.paragraph(offset)
	// The properties of a row with many cells are in another stream. Its end is
	// the only mark of a cell that seems out of a table.
	if mark == 0x07 && !inTable {
		inTable, endOfRow = true, true
	}
	switch {
	case inTable && !open:
		d.w.beginTable()
	case !inTable && open:
		d.w.endRow()
		d.w.endTable()
	}
	if endOfRow {
		d.text = nil
		d.w.endRow()

		return inTable
	}

	d.put(p)
	if inTable && mark == 0x07 {
		d.w.endCell()
	}

	return inTable
}

func (d *doc) put(p *paragraph) {
	d.w.begin(p)
	d.w.write(utf16Text(d.text))
	d.w.finish()
	d.text = d.text[:0]
}

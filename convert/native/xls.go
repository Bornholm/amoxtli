package native

import (
	"math"
	"strings"

	"github.com/pkg/errors"
)

// The records of an old Excel file this reader knows.
const (
	xlsFormula   = 0x0006
	xlsEnd       = 0x000a
	xls1904      = 0x0022
	xlsPassword  = 0x002f
	xlsContinue  = 0x003c
	xlsSheet     = 0x0085
	xlsManyRK    = 0x00bd
	xlsRichLabel = 0x00d6
	xlsStyle     = 0x00e0
	xlsStrings   = 0x00fc
	xlsLabelSST  = 0x00fd
	xlsNumber    = 0x0203
	xlsLabel     = 0x0204
	xlsTruth     = 0x0205
	xlsString    = 0x0207
	xlsRK        = 0x027e
	xlsFormat    = 0x041e
	xlsStart     = 0x0809
)

// xlsRecords gives each record from an offset to a function, until it returns
// false.
func xlsRecords(b []byte, at int, each func(kind int, body []byte, next int) bool) {
	for at >= 0 && at+4 <= len(b) {
		kind, size := u16(b, at), u16(b, at+2)
		next := at + 4 + size
		if !each(kind, span(b, at+4, size), next) {
			return
		}
		at = next
	}
}

// readXLS reads a workbook of Excel 95 to 2003.
func readXLS(data []byte, b *workbook) error {
	streams, err := compound(data, "Workbook", "Book")
	if err != nil {
		return err
	}
	stream := streams["Workbook"]
	if stream == nil {
		stream = streams["Book"]
	}

	return readBIFF(stream, b)
}

// readBIFF reads the stream of a workbook. Its first part describes what the
// sheets share.
func readBIFF(stream []byte, b *workbook) error {
	if u16(stream, 0) != xlsStart {
		return unreadable("broken file")
	}
	version := u16(stream, 4)
	if version != 0x0600 && version != 0x0500 {
		return unreadable("format too old")
	}

	x := &xls{unicode: version == 0x0600}
	type sheet struct {
		name string
		at   int
	}
	var sheets []sheet
	var used []int
	codes := map[int]string{}
	known := map[int]bool{}
	locked := false

	xlsRecords(stream, 0, func(kind int, body []byte, next int) bool {
		switch kind {
		case xlsPassword:
			locked = true

			return false
		case xls1904:
			x.since1904 = u16(body, 0) == 1
		case xlsSheet:
			// Visible, and a sheet of cells.
			if at := u32(body, 0); u8(body, 4)&3 == 0 && u8(body, 5) == 0 && !known[at] {
				known[at] = true
				sheets = append(sheets, sheet{x.short(body, 6), u32(body, 0)})
			}
		case xlsFormat:
			if x.unicode {
				codes[u16(body, 0)] = x.long(body, 2)
			} else {
				codes[u16(body, 0)] = x.short(body, 2)
			}
		case xlsStyle:
			used = append(used, u16(body, 2))
		case xlsStrings:
			parts := [][]byte{body}
			xlsRecords(stream, next, func(kind int, body []byte, _ int) bool {
				if kind == xlsContinue {
					parts = append(parts, body)
				}

				return kind == xlsContinue
			})
			x.words = sharedStrings(parts)
		case xlsEnd:
			return false
		}

		return true
	})
	if locked {
		return unreadable("protected by a password")
	}
	x.formats = formatsOf(used, codes)

	for _, s := range sheets {
		if b.ctx.Err() != nil {
			return errors.WithStack(b.ctx.Err())
		}
		if b.full() {
			b.short = true

			break
		}
		b.beginSheet(s.name)
		cells, short := x.sheet(stream, s.at)
		b.inOrder(cells)
		b.short = b.short || short
	}

	return nil
}

// xls is what the sheets of a workbook share.
type xls struct {
	unicode   bool
	since1904 bool
	words     []string
	formats   []numberFormat
}

// short reads a text whose length is one byte, and long one whose length is two.
func (x *xls) short(b []byte, at int) string { return x.text(b, at+1, u8(b, at)) }
func (x *xls) long(b []byte, at int) string  { return x.text(b, at+2, u16(b, at)) }

func (x *xls) text(b []byte, at, size int) string {
	switch {
	case !x.unicode:
		return narrow(span(b, at, size))
	case u8(b, at)&1 == 0:
		return latin(span(b, at+1, size))
	default:
		return wide(span(b, at+1, 2*size))
	}
}

// latin reads UTF-16 without its high bytes, which are zero.
func latin(b []byte) string {
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}

	return string(runes)
}

func (x *xls) number(style int, value float64) string {
	return formatAt(x.formats, style).show(value, x.since1904)
}

// sheet reads the cells of a sheet, by row. They come almost in order. It stops
// well past what the text may hold, and tells it.
func (x *xls) sheet(stream []byte, at int) (rows map[int][]cell, short bool) {
	rows = map[int][]cell{}
	size := 0
	add := func(row, column int, text string) {
		if text != "" {
			rows[row] = append(rows[row], cell{column, text})
			size += len(text) + len(" | ")
		}
	}
	// A chart inside the sheet has its own start and end.
	depth := 0
	var formula []byte

	xlsRecords(stream, at, func(kind int, body []byte, _ int) bool {
		if short = size > 2*maxSheetBytes; short {
			return false
		}
		switch kind {
		case xlsStart:
			depth++

			return true
		case xlsEnd:
			depth--

			return depth > 0
		}
		if depth != 1 {
			return depth > 0
		}

		row, column, style := u16(body, 0), u16(body, 2), u16(body, 4)
		switch kind {
		case xlsLabelSST:
			if i := u32(body, 6); len(body) >= 10 && i < len(x.words) {
				add(row, column, x.words[i])
			}
		case xlsLabel, xlsRichLabel:
			add(row, column, x.long(body, 6))
		case xlsNumber:
			if len(body) >= 14 {
				add(row, column, x.number(style, float(body, 6)))
			}
		case xlsRK:
			if len(body) >= 10 {
				add(row, column, x.number(style, compact(u32(body, 6))))
			}
		case xlsManyRK:
			for i := 4; i+6 <= len(body)-2; i += 6 {
				add(row, column+(i-4)/6, x.number(u16(body, i), compact(u32(body, i+2))))
			}
		case xlsTruth:
			if u8(body, 7) == 0 {
				add(row, column, truth(u8(body, 6) == 1))
			}
		case xlsFormula:
			formula = nil
			switch {
			case len(body) < 14:
			case u16(body, 12) != 0xffff:
				add(row, column, x.number(style, float(body, 6)))
			case u8(body, 6) == 0:
				// The text comes in the next record.
				formula = body
			case u8(body, 6) == 1:
				add(row, column, truth(u8(body, 8) == 1))
			}
		case xlsString:
			if formula != nil {
				add(u16(formula, 0), u16(formula, 2), x.long(body, 0))
				formula = nil
			}
		}

		return true
	})

	return rows, short
}

func float(b []byte, at int) float64 {
	return math.Float64frombits(uint64(uint32(u32(b, at))) | uint64(uint32(u32(b, at+4)))<<32)
}

// compact reads a number kept in four bytes.
func compact(rk int) float64 {
	value := 0.0
	if rk&2 != 0 {
		value = float64(int32(uint32(rk)) >> 2)
	} else {
		value = math.Float64frombits(uint64(rk&^3) << 32)
	}
	if rk&1 != 0 {
		value /= 100
	}

	return value
}

// sharedStrings reads the texts of a workbook, cut in records of 8 KiB. When a
// cut falls inside a text, its next part says again how wide its characters are.
func sharedStrings(parts [][]byte) []string {
	r := &pieces{parts: parts}
	r.skip(4)
	count := r.u16() | r.u16()<<16

	var words []string
	for range count {
		if r.done() {
			break
		}
		size, flags := r.u16(), r.byte()
		runs, extra := 0, 0
		if flags&8 != 0 {
			runs = r.u16()
		}
		if flags&4 != 0 {
			extra = r.u16() | r.u16()<<16
		}
		words = append(words, r.text(size, flags&1 != 0))
		r.skip(4*runs + extra)
	}

	return words
}

// pieces reads through several records.
type pieces struct {
	parts [][]byte
}

// next leaves the records read to their end.
func (r *pieces) next() (crossed bool) {
	for len(r.parts) > 0 && len(r.parts[0]) == 0 {
		r.parts = r.parts[1:]
		crossed = true
	}

	return crossed
}

func (r *pieces) done() bool {
	r.next()

	return len(r.parts) == 0
}

func (r *pieces) byte() int {
	if r.done() {
		return 0
	}
	c := r.parts[0][0]
	r.parts[0] = r.parts[0][1:]

	return int(c)
}

func (r *pieces) u16() int { return r.byte() | r.byte()<<8 }

func (r *pieces) skip(size int) {
	for size > 0 && !r.done() {
		n := min(size, len(r.parts[0]))
		r.parts[0] = r.parts[0][n:]
		size -= n
	}
}

func (r *pieces) text(size int, isWide bool) string {
	var out strings.Builder
	for size > 0 {
		if r.next() {
			isWide = r.byte()&1 != 0
		}
		if r.done() {
			break
		}
		if isWide {
			n := min(size, len(r.parts[0])/2)
			if n == 0 {
				r.skip(1)

				continue
			}
			out.WriteString(wide(r.parts[0][:2*n]))
			r.parts[0] = r.parts[0][2*n:]
			size -= n
		} else {
			n := min(size, len(r.parts[0]))
			out.WriteString(latin(r.parts[0][:n]))
			r.parts[0] = r.parts[0][n:]
			size -= n
		}
	}

	return out.String()
}

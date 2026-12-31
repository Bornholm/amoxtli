package native

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pkg/errors"
)

const (
	// maxSheetBytes bounds the text of a spreadsheet. Past it, a file is an
	// export of data: its first rows are enough to find it.
	maxSheetBytes = 256 << 10
	// maxBlockBytes is where a table is cut. The next one starts with the same
	// header, so that a section found alone says what its columns are.
	maxBlockBytes = 1500
	// maxSheetColumns is the last column read, a year of days and some more.
	maxSheetColumns = 512
	// maxCellBytes is about the longest text Excel takes in a cell.
	maxCellBytes = 32 << 10
)

// spreadsheet reads the sheets of an XLSX, ODS or XLS file, one section and its
// tables for each. It leaves out the hidden sheets, the formulas, the comments
// and the charts. It tells whether the end of the file was left out.
func spreadsheet(ctx context.Context, name string, data []byte) (text string, short bool, err error) {
	b := &workbook{ctx: ctx}

	// The content says what a file is better than its name: some programs give
	// the name .xls to anything.
	if bytes.HasPrefix(data, compoundMagic) {
		err = readXLS(data, b)
	} else {
		var archive *zip.Reader
		if archive, err = zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
			return "", false, unreadable("broken file")
		}
		if extension(name) == ".ods" {
			err = readODS(archive, b)
		} else {
			err = readXLSX(archive, b)
		}
	}
	if err = documentFault(ctx, err); err != nil {
		return "", false, err
	}
	b.endBlock()

	text = strings.TrimSpace(b.out.String())
	if text == "" {
		return "", false, nil
	}
	return title(name) + text + "\n", b.short, nil
}

// cell is a cell that holds something.
type cell struct {
	column int
	text   string
}

// workbook turns the rows of sheets into Markdown. An empty row ends a table.
type workbook struct {
	ctx context.Context
	out strings.Builder
	// name is the one of the current sheet, written before its first row.
	name string
	// last is the last row that held something.
	last int
	// header is the first row of the table, repeated when it is cut, and shown
	// tells that it was written once.
	header []cell
	shown  bool
	rows   [][]cell
	size   int
	// short tells that something was left out, and closed that a row did not
	// fit: the ones after it are left out too.
	short, closed bool
}

// length counts the rows not written yet, and the header they go with.
func (b *workbook) length() int {
	size := b.out.Len() + b.size
	if len(b.rows) > 0 || !b.shown {
		size += width(b.header)
	}

	return size
}

func (b *workbook) full() bool { return b.closed || b.length() > maxSheetBytes }

func (b *workbook) beginSheet(name string) {
	b.endBlock()
	b.name, b.last = strings.Join(strings.Fields(name), " "), 0
}

// row adds a row, whose cells are in the order of the columns. It tells whether
// it kept something of it.
func (b *workbook) row(index int, cells []cell) bool {
	kept := cells[:0:0]
	last := -1
	size := 0
	for _, c := range cells {
		if c.column >= maxSheetColumns {
			b.short = b.short || strings.TrimSpace(cut(c.text, maxCellBytes)) != ""

			break
		}
		if c.column <= last {
			continue
		}
		if size > maxSheetBytes {
			b.short = true

			break
		}
		last = c.column
		b.short = b.short || len(c.text) > maxCellBytes
		c.text = strings.ReplaceAll(strings.Join(strings.Fields(cut(c.text, maxCellBytes)), " "), "|", `\|`)
		if c.text != "" {
			kept = append(kept, c)
			size += len(c.text) + len(" | ")
		}
	}
	if len(kept) == 0 {
		return false
	}
	// The first row is kept whatever its size, which is bounded above.
	if length := b.length(); b.full() || length > 0 && length+size > maxSheetBytes {
		b.short, b.closed = true, true

		return false
	}

	if index > b.last+1 {
		b.endBlock()
	}
	b.last = index
	if b.name != "" {
		b.out.WriteString("## " + b.name + "\n\n")
		b.name = ""
	}

	switch {
	case b.header == nil && len(kept) == 1:
		// A title or a note above a table, or a list.
		b.out.WriteString(prose(strings.ReplaceAll(kept[0].text, `\|`, "|")) + "\n\n")
	case b.header == nil:
		b.header = kept
	default:
		b.rows = append(b.rows, kept)
		if b.size += size; b.size > max(maxBlockBytes, 2*width(b.header)) {
			b.flush()
		}
	}

	return true
}

func width(cells []cell) int {
	total := 0
	for _, c := range cells {
		total += len(c.text) + len(" | ")
	}

	return total
}

func (b *workbook) endBlock() {
	if len(b.rows) > 0 || !b.shown {
		b.flush()
	}
	b.header, b.shown = nil, false
}

// flush writes the rows kept so far as a table, without the columns that are
// empty in all of them.
func (b *workbook) flush() {
	if b.header == nil {
		return
	}

	used := map[int]bool{}
	if !b.shown {
		for _, c := range b.header {
			used[c.column] = true
		}
	}
	for _, row := range b.rows {
		for _, c := range row {
			used[c.column] = true
		}
	}

	line := func(row []cell) {
		b.out.WriteString("|")
		next := 0
		for column := range maxSheetColumns {
			if !used[column] {
				continue
			}
			for next < len(row) && row[next].column < column {
				next++
			}
			if next < len(row) && row[next].column == column {
				b.out.WriteString(" " + row[next].text)
			}
			b.out.WriteString(" |")
		}
		b.out.WriteString("\n")
	}
	line(b.header)
	b.out.WriteString("|" + strings.Repeat(" --- |", len(used)) + "\n")
	for _, row := range b.rows {
		line(row)
	}
	b.out.WriteString("\n")

	b.rows, b.size, b.shown = nil, 0, true
}

// numberFormat is what a cell shows of its number.
type numberFormat struct {
	// decimals is how many are shown, -1 for as many as there are.
	decimals int
	// suffix is a unit after the number.
	suffix  string
	percent bool
	// A date shows some of these.
	day, month, year, hour, second bool
	// elapsed is a duration, that goes over 24 hours.
	elapsed bool
}

var plainNumber = numberFormat{decimals: -1}

// builtinFormats are the ones a file of Excel names by a number alone.
var builtinFormats = func() map[int]string {
	formats := map[int]string{
		1: "0", 2: "0.00", 3: "0", 4: "0.00", 9: "0%", 10: "0.00%",
		14: "d/m/y", 15: "d/m/y", 16: "d/m/y", 17: "m/y", 18: "h:m", 19: "h:m:s", 20: "h:m", 21: "h:m:s", 22: "d/m/y h:m",
		37: "0", 38: "0", 39: "0.00", 40: "0.00", 41: "0", 42: "0", 43: "0.00", 44: "0.00", 45: "m:s", 46: "[h]:m:s", 47: "m:s",
	}
	// The dates of the East Asian versions.
	for _, span := range [][2]int{{27, 31}, {36, 36}, {50, 54}, {57, 58}} {
		for id := span[0]; id <= span[1]; id++ {
			formats[id] = "d/m/y"
		}
	}

	return formats
}()

const currencies = "€$£¥"

// parseFormat reads the code of a number format, such as `#,##0.00 "€"`.
func parseFormat(code string) numberFormat {
	f := numberFormat{}
	letters := strings.Builder{}
	decimals, point, digits := 0, false, false

	runes := []rune(code)
scan:
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; r {
		case ';':
			// The next part is for the negative numbers.
			break scan
		case '\\', '_', '*':
			if i++; r == '\\' && i < len(runes) && strings.ContainsRune(currencies, runes[i]) {
				f.suffix = " " + string(runes[i])
			}
		case '"', '[':
			closing := map[rune]rune{'"': '"', '[': ']'}[r]
			end := i + 1
			for end < len(runes) && runes[end] != closing {
				end++
			}
			inside := strings.TrimSpace(string(runes[i+1 : end]))
			switch {
			case r == '"' && inside != "" && strings.Trim(inside, currencies) == "":
				f.suffix = " " + inside
			case r == '[' && strings.HasPrefix(inside, "$"):
				// A currency and a language, such as [$€-40C] or [$-409].
				if currency, _, _ := strings.Cut(inside[1:], "-"); strings.TrimSpace(currency) != "" {
					f.suffix = " " + strings.TrimSpace(currency)
				}
			case r == '[' && inside != "" && strings.Trim(strings.ToLower(inside), "hms") == "":
				f.elapsed = true
			}
			i = end
		case '€', '$', '£', '¥':
			f.suffix = " " + string(r)
		case '%':
			f.percent = true
		case '.':
			point = true
		case '0', '#', '?':
			digits = true
			if point {
				decimals++
			}
		default:
			letters.WriteRune(r)
		}
	}

	shown := strings.ToLower(letters.String())
	if strings.Contains(shown, "general") || strings.Contains(shown, "standard") {
		return numberFormat{decimals: -1, suffix: f.suffix}
	}
	shown = strings.NewReplacer("am/pm", "", "a/p", "").Replace(shown)
	f.year = strings.Contains(shown, "y")
	f.day = strings.Contains(shown, "d")
	f.hour = strings.ContainsAny(shown, "h")
	f.second = strings.Contains(shown, "s")
	// The same letter is for the months and the minutes.
	f.month = strings.Contains(shown, "m") && (f.year || f.day || !f.hour && !f.second)
	f.hour = f.hour || f.second
	if f.decimals = decimals; !digits || strings.Contains(shown, "e") || strings.Contains(shown, "/") {
		f.decimals = -1
	}

	return f
}

// show writes a number as its cell shows it. since1904 is for the dates of the
// old Excel for Mac.
func (f numberFormat) show(value float64, since1904 bool) string {
	const lastDay = 2958466 // the year 10000

	switch {
	case math.IsNaN(value) || math.IsInf(value, 0):
		return ""
	case f.elapsed && math.Abs(value) < lastDay:
		minutes := int64(math.Round(math.Abs(value) * 24 * 60))
		sign := ""
		if value < 0 && minutes > 0 {
			sign = "-"
		}

		return sign + strconv.FormatInt(minutes/60, 10) + ":" + twoDigits(minutes%60)
	case (f.day || f.month || f.year || f.hour) && value >= 0 && value < lastDay:
		return f.date(value, since1904)
	case f.percent:
		value *= 100
	}

	text := ""
	if f.decimals >= 0 {
		text = strconv.FormatFloat(value, 'f', min(f.decimals, 10), 64)
	} else {
		// Excel keeps fifteen digits: past them is the noise of the sums.
		rounded, err := strconv.ParseFloat(strconv.FormatFloat(value, 'g', 15, 64), 64)
		if err != nil {
			rounded = value
		}
		verb := byte('f')
		if size := math.Abs(rounded); size >= 1e21 || size > 0 && size < 1e-9 {
			verb = 'g'
		}
		text = strconv.FormatFloat(rounded, verb, -1, 64)
	}
	// A negative number rounded to zero has no sign.
	if strings.HasPrefix(text, "-") && strings.Trim(text, "-0.") == "" {
		text = text[1:]
	}
	if f.percent {
		text += "%"
	}

	return text + f.suffix
}

func twoDigits(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}

	return strconv.FormatInt(n, 10)
}

// date writes a date as ISO 8601 does, with the parts that its cell shows: the
// order of the days and months in the file depends on who reads it.
func (f numberFormat) date(value float64, since1904 bool) string {
	start := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	switch {
	case since1904:
		start = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	case value < 60:
		// Excel counts a 29 February 1900 that did not exist.
		start = start.AddDate(0, 0, 1)
	}
	day, part := math.Modf(value)
	at := start.AddDate(0, 0, int(day)).Add(time.Duration(math.Round(part*24*60*60)) * time.Second)

	var parts []string
	switch {
	case f.day:
		parts = append(parts, at.Format(time.DateOnly))
	case f.month:
		parts = append(parts, at.Format("2006-01"))
	case f.year:
		parts = append(parts, at.Format("2006"))
	}
	switch {
	case f.second:
		parts = append(parts, at.Format("15:04:05"))
	case f.hour:
		parts = append(parts, at.Format("15:04"))
	}

	return strings.Join(parts, " ")
}

// readXLSX reads a workbook of Excel.
func readXLSX(archive *zip.Reader, b *workbook) error {
	document, err := mainPart(b.ctx, archive, "xl/workbook.xml")
	if err != nil {
		return err
	}
	folder := path.Dir(document)

	type sheet struct{ name, relation string }
	var sheets []sheet
	since1904 := false
	found, err := eachElement(b.ctx, archive, document, func(e xml.StartElement) bool {
		switch e.Name.Local {
		case "workbookPr":
			value := attribute(e, "date1904")
			since1904 = value == "1" || value == "true"
		case "sheet":
			if state := attribute(e, "state"); state == "" || state == "visible" {
				sheets = append(sheets, sheet{attribute(e, "name"), attribute(e, "id")})
			}
		}

		return true
	})
	if err != nil {
		return err
	}
	if !found {
		return unreadable("broken file")
	}

	// A sheet of a chart has another type.
	files := map[string]string{}
	if _, err = eachElement(b.ctx, archive, path.Join(folder, "_rels", path.Base(document)+".rels"), func(e xml.StartElement) bool {
		if target := attribute(e, "Target"); strings.HasSuffix(attribute(e, "Type"), "/worksheet") {
			if strings.HasPrefix(target, "/") {
				target = strings.TrimPrefix(target, "/")
			} else {
				target = path.Join(folder, target)
			}
			files[attribute(e, "Id")] = target
		}

		return true
	}); err != nil {
		return err
	}

	formats, err := excelFormats(b.ctx, archive, path.Join(folder, "styles.xml"))
	if err != nil {
		return err
	}
	// The first texts are the ones of the first rows.
	words, err := excelStrings(b.ctx, archive, path.Join(folder, "sharedStrings.xml"))
	if err = b.partial(err); err != nil {
		return err
	}

	for _, s := range sheets {
		if b.full() {
			b.short = true

			break
		}
		b.beginSheet(s.name)
		if err := readExcelSheet(archive, files[s.relation], b, words, formats, since1904); err != nil {
			return err
		}
	}

	return nil
}

// excelFormats returns the number format of each style of cell.
func excelFormats(ctx context.Context, archive *zip.Reader, name string) ([]numberFormat, error) {
	codes := map[int]string{}
	var used []int
	reader, err := part(archive, name)
	if err != nil || reader == nil {
		return nil, err
	}
	defer reader.Close()

	inCells := false
	err = elements(ctx, reader, func(e xml.StartElement) bool {
		id, _ := strconv.Atoi(attribute(e, "numFmtId"))
		switch e.Name.Local {
		case "cellXfs":
			inCells = true
		case "numFmt":
			codes[id] = attribute(e, "formatCode")
		case "xf":
			if inCells {
				used = append(used, id)
			}
		case "dxfs":
			// The formats of the conditions have their own numbers.
			return false
		}

		return true
	}, func(name xml.Name) {
		if name.Local == "cellXfs" {
			inCells = false
		}
	}, func([]byte) {})

	return formatsOf(used, codes), err
}

// formatsOf turns the numbers of formats into what they show.
func formatsOf(used []int, codes map[int]string) []numberFormat {
	formats := make([]numberFormat, len(used))
	known := map[int]numberFormat{}
	for i, id := range used {
		f, ok := known[id]
		if !ok {
			f = plainNumber
			if code := cmp.Or(codes[id], builtinFormats[id]); code != "" {
				f = parseFormat(code)
			}
			known[id] = f
		}
		formats[i] = f
	}

	return formats
}

func formatAt(formats []numberFormat, i int) numberFormat {
	if i < 0 || i >= len(formats) {
		return plainNumber
	}

	return formats[i]
}

// excelStrings reads the texts that the cells name by their number.
func excelStrings(ctx context.Context, archive *zip.Reader, name string) ([]string, error) {
	reader, err := part(archive, name)
	if err != nil || reader == nil {
		return nil, err
	}
	defer reader.Close()

	var (
		words []string
		text  strings.Builder
	)
	inText := false
	err = elements(ctx, reader, func(e xml.StartElement) bool {
		inText = e.Name.Local == "t"

		// How to say a text in Japanese.
		return e.Name.Local != "rPh"
	}, func(name xml.Name) {
		inText = false
		if name.Local == "si" {
			words = append(words, text.String())
			text.Reset()
		}
	}, func(data []byte) {
		if inText {
			text.Write(data)
		}
	})

	return words, err
}

func readExcelSheet(archive *zip.Reader, name string, b *workbook, words []string, formats []numberFormat, since1904 bool) error {
	reader, err := part(archive, name)
	if err != nil || reader == nil {
		return err
	}
	defer reader.Close()

	var (
		cells       []cell
		text        strings.Builder
		kind        string
		style       int
		inText      bool
		row, column = 0, -1
	)

	err = elements(b.ctx, reader, func(e xml.StartElement) bool {
		inText = false
		switch e.Name.Local {
		case "row":
			if b.full() {
				b.short = true

				return false
			}
			row, column = row+1, -1
			if n, err := strconv.Atoi(attribute(e, "r")); err == nil {
				row = n
			}
			cells = cells[:0]
		case "c":
			if column++; attribute(e, "r") != "" {
				column = columnOf(attribute(e, "r"))
			}
			kind = attribute(e, "t")
			style, _ = strconv.Atoi(attribute(e, "s"))
			text.Reset()
		case "v", "t":
			inText = true
		case "f", "rPh", "extLst":
			return false
		}

		return true
	}, func(name xml.Name) {
		inText = false
		switch name.Local {
		case "c":
			shown := text.String()
			switch kind {
			case "s":
				i, err := strconv.Atoi(strings.TrimSpace(shown))
				if shown = ""; err == nil && i >= 0 && i < len(words) {
					shown = words[i]
				}
			case "b":
				shown = truth(strings.TrimSpace(shown) == "1")
			case "", "n":
				if value, err := strconv.ParseFloat(strings.TrimSpace(shown), 64); err == nil {
					shown = formatAt(formats, style).show(value, since1904)
				}
			}
			if shown != "" {
				cells = append(cells, cell{column, shown})
			}
		case "row":
			b.row(row, cells)
		}
	}, func(data []byte) {
		if inText {
			text.Write(data)
		}
	})

	return b.partial(err)
}

// partial keeps what was read of a sheet too large.
func (b *workbook) partial(err error) error {
	if errors.Is(err, errTooMuchText) && b.ctx.Err() == nil {
		b.short = true

		return nil
	}

	return err
}

func truth(value bool) string {
	if value {
		return "TRUE"
	}

	return "FALSE"
}

// columnOf reads the column of a reference such as AB12, 0 for A.
func columnOf(reference string) int {
	column := 0
	for _, r := range reference {
		if r < 'A' || r > 'Z' || column > maxSheetColumns {
			break
		}
		column = column*26 + int(r-'A') + 1
	}

	return column - 1
}

// thousands are the spaces inside a number: a search for 12500 finds it only
// without them. LibreOffice writes them as spaces that do not break the line.
var thousands = regexp.MustCompile(`(\d)[\x{a0}\x{202f}](\d{3,})\b`)

func ungroup(text string) string {
	// The groups of a number follow one another: each pass joins the last one.
	for {
		joined := thousands.ReplaceAllString(text, "$1$2")
		if joined == text {
			return text
		}
		text = joined
	}
}

// readODS reads a spreadsheet of LibreOffice. Its cells hold the text they show.
func readODS(archive *zip.Reader, b *workbook) error {
	if err := refuseLocked(b.ctx, archive); err != nil {
		return err
	}
	reader, err := part(archive, "content.xml")
	if err != nil {
		return err
	}
	if reader == nil {
		return unreadable("broken file")
	}
	defer reader.Close()

	repeated := func(e xml.StartElement, name string) int {
		n, err := strconv.Atoi(attribute(e, name))
		if err != nil {
			return 1
		}

		return max(n, 1)
	}

	var (
		cells                     []cell
		text                      strings.Builder
		style                     string
		hidden                    = map[string]bool{}
		inTable, inCell           bool
		row, column, rows, copies int
	)

	err = elements(b.ctx, reader, func(e xml.StartElement) bool {
		switch e.Name.Local {
		case "tracked-changes", "annotation", "shapes", "forms", "scripts", "object", "binary-data", "desc", "title", "content-validations":
			return false
		case "style":
			style = attribute(e, "name")
		case "table-properties":
			if attribute(e, "display") == "false" {
				hidden[style] = true
			}
		case "table":
			if inTable || hidden[attribute(e, "style-name")] {
				return false
			}
			inTable, row = true, 0
			b.beginSheet(attribute(e, "name"))
		case "table-row":
			if b.full() {
				b.short = true

				return false
			}
			rows, column = repeated(e, "number-rows-repeated"), 0
			cells = cells[:0]
		case "table-cell", "covered-table-cell":
			copies = repeated(e, "number-columns-repeated")
			inCell = true
			text.Reset()
		case "p", "s", "tab", "line-break":
			text.WriteString(" ")
		}

		return true
	}, func(name xml.Name) {
		switch name.Local {
		case "table-cell", "covered-table-cell":
			inCell = false
			if shown := strings.TrimSpace(ungroup(text.String())); shown != "" {
				for i := range min(copies, max(maxSheetColumns+1-column, 1)) {
					cells = append(cells, cell{column + i, shown})
				}
			}
			column = min(column+copies, maxSheetColumns)
		case "table-row":
			if len(cells) > 0 {
				// A broken file may repeat a row billions of times.
				for i := 1; i <= rows && b.row(row+i, cells); i++ {
				}
			}
			row += rows
		case "table":
			inTable = false
		}
	}, func(data []byte) {
		if inCell {
			text.Write(data)
		}
	})

	return b.partial(err)
}

// cut keeps the start of a text, whole characters only.
func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}

	return text[:limit]
}

// inOrder sorts the cells of a sheet read out of order, then gives its rows.
func (b *workbook) inOrder(cells map[int][]cell) {
	rows := make([]int, 0, len(cells))
	for row := range cells {
		rows = append(rows, row)
	}
	slices.Sort(rows)
	for _, row := range rows {
		slices.SortStableFunc(cells[row], func(x, y cell) int { return cmp.Compare(x.column, y.column) })
		b.row(row+1, cells[row])
	}
}

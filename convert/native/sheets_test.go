package native

import (
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
)

const odsSpace = `xmlns:office="o" xmlns:text="t" xmlns:table="ta" xmlns:style="s"`

func xlsx(sheets ...string) map[string]string {
	parts := map[string]string{
		"xl/styles.xml": `<styleSheet><numFmts><numFmt numFmtId="164" formatCode="#,##0.00\ &quot;€&quot;"/><numFmt numFmtId="165" formatCode="mmmm\ yyyy"/></numFmts>
			<cellStyleXfs><xf numFmtId="9"/></cellStyleXfs>
			<cellXfs><xf numFmtId="0"/><xf numFmtId="14"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="9"/></cellXfs></styleSheet>`,
		"xl/sharedStrings.xml": `<sst><si><t>Poste</t></si><si><r><t>Mon</t></r><r><t>tant</t></r><rPh><t>furigana</t></rPh></si></sst>`,
	}
	list, relations := "", ""
	for i, sheet := range sheets {
		n := strconv.Itoa(i + 1)
		state := ""
		if strings.HasPrefix(sheet, "hidden") {
			state, sheet = ` state="hidden"`, strings.TrimPrefix(sheet, "hidden")
		}
		list += `<sheet name="Feuille ` + n + `" sheetId="9` + n + `" r:id="r` + n + `"` + state + `/>`
		relations += `<Relationship Id="r` + n + `" Type="http://x/worksheet" Target="worksheets/s` + n + `.xml"/>`
		parts["xl/worksheets/s"+n+".xml"] = `<worksheet><sheetData>` + sheet + `</sheetData></worksheet>`
	}
	parts["xl/workbook.xml"] = `<workbook xmlns:r="r"><sheets>` + list + `</sheets></workbook>`
	parts["xl/_rels/workbook.xml.rels"] = `<Relationships>` + relations + `</Relationships>`

	return parts
}

func ods(body string) map[string]string {
	return map[string]string{"content.xml": `<office:document-content ` + odsSpace + `><office:automatic-styles>
		<style:style style:name="cache"><style:table-properties table:display="false"/></style:style></office:automatic-styles>
		<office:body><office:spreadsheet>` + body + `</office:spreadsheet></office:body></office:document-content>`}
}

func TestSpreadsheetsAreRead(t *testing.T) {
	for name, c := range map[string]struct {
		file  string
		parts map[string]string
		want  string
	}{
		"xlsx": {"budget.xlsx", xlsx(
			`<row r="1"><c r="A1" t="inlineStr"><is><t>Budget | 2026</t></is></c></row>`+
				`<row r="3"><c r="B3" t="s"><v>0</v></c><c r="D3" t="s"><v>1</v></c><c r="E3" t="str"><v>Date</v></c><c r="F3" t="str"><v>Vide</v></c></row>`+
				`<row r="4"><c r="B4" t="str"><f>A1&amp;"x"</f><v>Toit</v></c><c r="C4" s="1"/><c r="D4" s="2"><v>1234.5</v></c><c r="E4" s="1"><v>46023</v></c></row>`+
				`<row r="5"><c r="B5" t="b"><v>1</v></c><c r="D5"><v>0.30000000000000004</v></c><c r="E5" s="3"><v>46023</v></c></row>`,
			`hidden<row r="1"><c r="A1"><v>42</v></c></row>`,
			`<row><c><v>1</v></c><c s="4"><v>0.2</v></c></row>`),
			"# budget\n\n## Feuille 1\n\nBudget | 2026\n\n| Poste | Montant | Date | Vide |\n| --- | --- | --- | --- |\n" +
				"| Toit | 1234.50 € | 2026-01-01 | |\n| TRUE | 0.3 | 2026-01 | |\n\n## Feuille 3\n\n| 1 | 20% |\n| --- | --- |\n"},
		"ods": {"b.ods", ods(
			`<table:table table:name="Lots"><table:shapes><text:p>dessin</text:p></table:shapes><table:table-row table:number-rows-repeated="2"><table:table-cell table:number-columns-repeated="16384"/></table:table-row>` +
				`<table:table-row><table:table-cell><text:p>Lot</text:p></table:table-cell><table:table-cell table:number-columns-repeated="2"/><table:table-cell><office:annotation><text:p>note</text:p></office:annotation><text:p>Prix</text:p><text:p>HT</text:p></table:table-cell></table:table-row>` +
				`<table:table-row table:number-rows-repeated="2"><table:table-cell><text:p>a</text:p></table:table-cell><table:covered-table-cell table:number-columns-repeated="2"/><table:table-cell><text:p>1` + "\u202f" + `234` + "\u202f" + `567,89` + "\u00a0" + `€</text:p></table:table-cell></table:table-row></table:table>` +
				`<table:table table:name="Cachée" table:style-name="cache"><table:table-row><table:table-cell><text:p>secret</text:p></table:table-cell></table:table-row></table:table>`),
			"# b\n\n## Lots\n\n| Lot | Prix HT |\n| --- | --- |\n| a | 1234567,89 € |\n| a | 1234567,89 € |\n"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := converted(t, "Dossier/"+c.file, archiveOf(t, c.parts))
			if err != nil || got != c.want {
				t.Errorf("%v\ngot  %q\nwant %q", err, got, c.want)
			}
		})
	}
}

func TestLongTablesAreCut(t *testing.T) {
	rows := func(n int) string {
		var out strings.Builder
		out.WriteString(`<row><c t="str"><v>Nom</v></c><c t="str"><v>Ville</v></c></row>`)
		for range n {
			out.WriteString(`<row><c t="str"><v>Untel</v></c><c t="str"><v>Dijon</v></c></row>`)
		}

		return out.String()
	}
	read := func(n int) (string, bool) {
		text, err := converted(t, "a.xlsx", archiveOf(t, xlsx(rows(n))))
		if err != nil {
			t.Fatal(err)
		}

		return text, strings.HasPrefix(text, "---\ntruncated: true\n---\n\n# a\n")
	}

	// Each part of the table has the header, and no row is lost.
	text, short := read(1000)
	if headers := strings.Count(text, "| Nom | Ville |\n| --- | --- |\n"); headers < 8 || headers != strings.Count(text, "\n\n")-1 {
		t.Errorf("%d headers in %d blocks", headers, strings.Count(text, "\n\n"))
	}
	if n := strings.Count(text, "| Untel | Dijon |\n"); n != 1000 || short {
		t.Errorf("%d rows, short = %v", n, short)
	}

	text, short = read(40000)
	if !short || len(text) > maxSheetBytes+2*maxBlockBytes {
		t.Errorf("short = %v, %d bytes", short, len(text))
	}
}

func TestNumbersReadAsTheyShow(t *testing.T) {
	for _, c := range []struct {
		code  string
		value float64
		want  string
	}{
		{"General", 1234567, "1234567"},
		{"General", 0.1 + 0.2, "0.3"},
		{"General", 1e-12, "1e-12"},
		{"@", 12, "12"},
		{"0.0", 2.25, "2.2"},
		{"#,##0", 1234.6, "1235"},
		{`_-* #,##0.00\ [$€-40C]_-;\-* #,##0.00\ [$€-40C]_-`, 12, "12.00 €"},
		{`"$"#,##0.00`, 3, "3.00 $"},
		{`$#,##0`, 3, "3 $"},
		{`#,##0\ [$CHF-807]`, 3, "3 CHF"},
		{`[$-409]0`, 3, "3"},
		{"0.00", -0.001, "0.00"},
		{"General", math.Copysign(0, -1), "0"},
		{"General", -0.5, "-0.5"},
		{"[Red]0.00%", 0.1234, "12.34%"},
		{"0.00E+00", 1500, "1500"},
		{"# ?/?", 0.5, "0.5"},
		{"dd/mm/yyyy", 1, "1900-01-01"},
		{"dd/mm/yyyy", 61, "1900-03-01"},
		{"[$-40C]d\\ mmmm\\ yyyy;@", 46023, "2026-01-01"},
		{"d/m/y h:mm", 46023.75, "2026-01-01 18:00"},
		{"yyyy", 46023, "2026"},
		{"mmm", 46023, "2026-01"},
		{"h:mm AM/PM", 0.5, "12:00"},
		{"mm:ss", 0.5, "12:00:00"},
		{"[h]:mm", 1.5, "36:00"},
		{"[h]:mm", -0.5, "-12:00"},
		{`"dossier" 0`, 7, "7"},
		{"dd/mm/yyyy", -1, "-1"},
		{"dd/mm/yyyy", math.Inf(1), ""},
	} {
		if got := parseFormat(c.code).show(c.value, false); got != c.want {
			t.Errorf("%s of %v = %q, want %q", c.code, c.value, got, c.want)
		}
	}
	if got := parseFormat("dd/mm/yyyy").show(0, true); got != "1904-01-01" {
		t.Errorf("1904: %q", got)
	}
}

// record writes a record of an old workbook from numbers and texts.
func record(kind uint16, fields ...any) []byte {
	var body []byte
	for _, field := range fields {
		switch field := field.(type) {
		case string:
			body = append(body, field...)
		default:
			body, _ = binary.Append(body, binary.LittleEndian, field)
		}
	}

	return append(binary.LittleEndian.AppendUint16(binary.LittleEndian.AppendUint16(nil, kind), uint16(len(body))), body...)
}

func joined(records ...[]byte) []byte {
	var out []byte
	for _, r := range records {
		out = append(out, r...)
	}

	return out
}

func inUTF16(text string) string {
	var out []byte
	for _, unit := range utf16.Encode([]rune(text)) {
		out = binary.LittleEndian.AppendUint16(out, unit)
	}

	return string(out)
}

// oldWorkbook has one visible sheet and a hidden one.
func oldWorkbook(sheet ...[]byte) []byte {
	head := func(at uint32) []byte {
		return joined(
			record(xlsStart, uint16(0x600), uint16(5)),
			record(xlsFormat, uint16(170), uint16(10), uint8(0), "dd/mm/yyyy"),
			record(xlsStyle, uint16(0), uint16(0)),
			record(xlsStyle, uint16(0), uint16(170)),
			record(xlsSheet, uint32(4), uint8(1), uint8(0), uint8(1), uint8(0), "x"),
			record(xlsSheet, at, uint8(0), uint8(0), uint8(4), uint8(0), "Pr\xeat"),
			// The first text has two runs of a style, the second is cut in the
			// middle, where its characters become wide.
			record(xlsStrings, uint32(3), uint32(3), uint16(3), uint8(8), uint16(2), "Nom", "12345678", uint16(6), uint8(0), "\xe9t"),
			record(xlsContinue, uint8(1), inUTF16("é €5"), uint16(1), uint8(1), inUTF16("œ")),
			record(xlsEnd),
		)
	}

	return joined(append([][]byte{head(uint32(len(head(0)))), record(xlsStart, uint16(0x600), uint16(16))}, sheet...)...)
}

func readOld(t *testing.T, stream []byte) (string, error) {
	t.Helper()
	b := &workbook{ctx: t.Context()}
	err := readBIFF(stream, b)
	b.endBlock()

	return b.out.String(), err
}

func TestOldWorkbooksAreRead(t *testing.T) {
	at := func(row, column, style uint16) []any { return []any{row, column, style} }
	cellOf := func(kind uint16, where []any, fields ...any) []byte { return record(kind, append(where, fields...)...) }

	got, err := readOld(t, oldWorkbook(
		// Out of order.
		cellOf(xlsNumber, at(1, 1, 1), 46023.0),
		cellOf(xlsLabelSST, at(0, 0, 0), uint32(0)),
		cellOf(xlsLabelSST, at(0, 1, 0), uint32(1)),
		cellOf(xlsLabel, at(0, 2, 0), uint16(3), uint8(0), "sel"),
		cellOf(xlsFormula, at(1, 0, 0), uint8(0), uint8(0), uint32(0), uint16(0xffff), uint16(0)),
		record(xlsString, uint16(2), uint8(0), "ok"),
		cellOf(xlsFormula, at(1, 2, 0), 1.5),
		// A chart in the sheet.
		record(xlsStart, uint16(0x600), uint16(0x20)), cellOf(xlsNumber, at(1, 3, 0), 99.0), record(xlsEnd),
		record(xlsManyRK, uint16(2), uint16(0), uint16(0), uint32(7<<2|2), uint16(0), uint32(1234<<2|3), uint16(1)),
		cellOf(xlsTruth, at(2, 2, 0), uint8(1), uint8(0)),
		cellOf(xlsTruth, at(2, 3, 0), uint8(7), uint8(1)),
		record(xlsEnd),
		cellOf(xlsNumber, at(3, 0, 0), 5.0),
	))
	want := "## Prêt\n\n| Nom | été €5 | sel |\n| --- | --- | --- |\n| ok | 2026-01-01 | 1.5 |\n| 7 | 12.34 | TRUE |\n\n"
	if err != nil || got != want {
		t.Errorf("%v\ngot  %q\nwant %q", err, got, want)
	}

	// Excel 95 has one byte for each character, and no flags.
	head := func(at uint32) []byte {
		return joined(record(xlsStart, uint16(0x500), uint16(5)), record(xlsSheet, at, uint8(0), uint8(0), uint8(2), "\x80t"), record(xlsEnd))
	}
	got, err = readOld(t, joined(head(uint32(len(head(0)))), record(xlsStart, uint16(0x500), uint16(16)),
		record(xlsLabel, uint16(0), uint16(0), uint16(0), uint16(4), "\x9cufs"), record(xlsEnd)))
	if err != nil || got != "## €t\n\nœufs\n\n" {
		t.Errorf("Excel 95: %q, %v", got, err)
	}

	for want, stream := range map[string][]byte{
		"protected by a password": joined(record(xlsStart, uint16(0x600), uint16(5)), record(xlsPassword, uint16(1))),
		"format too old":          record(xlsStart, uint16(0x400), uint16(5)),
		"broken file":             nil,
	} {
		_, err := readOld(t, stream)
		var fault unreadable
		if !errors.As(err, &fault) || string(fault) != want {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func FuzzOldWorkbook(f *testing.F) {
	f.Add(oldWorkbook(record(xlsLabelSST, uint16(0), uint16(0), uint16(0), uint32(1)), record(xlsManyRK, uint16(2), uint16(0), uint16(0), uint32(7), uint16(1))))
	f.Fuzz(func(t *testing.T, stream []byte) {
		_, err := readOld(t, stream)
		var fault unreadable
		if err != nil && !errors.As(err, &fault) {
			t.Error(err)
		}
	})
}

func FuzzSpreadsheet(f *testing.F) {
	f.Add(`<row r="1"><c r="A1" s="1"><v>1</v></c><c r="ZZZZZZ9" t="s"><v>0</v></c></row>`, true)
	f.Add(`<table:table><table:table-row table:number-rows-repeated="9"><table:table-cell table:number-columns-repeated="9"><text:p>a</text:p></table:table-cell></table:table-row></table:table>`, false)
	f.Fuzz(func(t *testing.T, content string, excel bool) {
		name, parts := "a.ods", ods(content)
		if excel {
			name, parts = "a.xlsx", xlsx(content)
		}
		_, _, err := spreadsheet(t.Context(), name, archiveOf(t, parts))
		var fault unreadable
		if err != nil && !errors.As(err, &fault) {
			t.Error(err)
		}
	})
}

// A small file may describe a huge sheet.
func TestHugeSheetsAreCut(t *testing.T) {
	line := func(rows, column int, text string) map[string]string {
		return ods(`<table:table table:name="F"><table:table-row table:number-rows-repeated="` + strconv.Itoa(rows) + `"><table:table-cell table:number-columns-repeated="` + strconv.Itoa(column) + `"/>` +
			`<table:table-cell table:number-columns-repeated="600"><text:p>` + text + `</text:p></table:table-cell></table:table-row></table:table>`)
	}
	for name, c := range map[string]struct {
		parts map[string]string
		empty bool
	}{
		"rows past the last column": {line(math.MaxInt32, maxSheetColumns, "a"), true},
		"rows without end":          {line(math.MaxInt32, 0, "a"), false},
		"long cells":                {line(3, 0, strings.Repeat("a", maxCellBytes)), false},
	} {
		text, short, err := spreadsheet(t.Context(), "a.ods", archiveOf(t, c.parts))
		if err != nil || !c.empty && !short || (text == "") != c.empty || len(text) > maxTextBytes {
			t.Errorf("%s: short = %v, %d bytes, %v", name, short, len(text), err)
		}
	}

	// The first rows are there when the list of the texts is too long.
	many := xlsx(`<row r="1"><c r="A1" t="s"><v>0</v></c></row>`)
	many["xl/sharedStrings.xml"] = `<sst><si><t>Poste</t></si><si><t>` + strings.Repeat("a", maxPartBytes) + `</t></si></sst>`
	if text, short, err := spreadsheet(t.Context(), "a.xlsx", archiveOf(t, many)); err != nil || !short || !strings.Contains(text, "Poste") {
		t.Errorf("many texts: short = %v, %d bytes, %v", short, len(text), err)
	}

	var cells [][]byte
	for row := range 40000 {
		cells = append(cells, record(xlsLabel, uint16(row), uint16(0), uint16(0), uint16(40), uint8(0), strings.Repeat("a", 40)))
	}
	b := &workbook{ctx: t.Context()}
	if err := readBIFF(oldWorkbook(cells...), b); err != nil || !b.short || b.out.Len() > 2*maxSheetBytes {
		t.Errorf("old: short = %v, %d bytes, %v", b.short, b.out.Len(), err)
	}
}

func TestSizeOfASpreadsheet(t *testing.T) {
	long := func(n int) []cell { return []cell{{0, strings.Repeat("a", n)}, {1, strings.Repeat("b", n)}} }

	// A last row that does not fit is left out, and told.
	b := &workbook{ctx: t.Context()}
	for row := 1; row <= 5; row++ {
		b.row(row, long(maxCellBytes))
	}
	b.endBlock()
	if !b.short || b.out.Len() > maxSheetBytes+maxBlockBytes {
		t.Errorf("short = %v, %d bytes", b.short, b.out.Len())
	}

	// The header written with its rows does not count again.
	b = &workbook{ctx: t.Context()}
	b.row(1, long(maxCellBytes))
	b.row(2, long(2*maxCellBytes/3))
	b.row(3, long(maxCellBytes))
	b.row(4, long(maxCellBytes/2))
	if len(b.rows) != 0 || b.length() != b.out.Len() || b.short {
		t.Errorf("%d rows left, %d for %d bytes, short = %v", len(b.rows), b.length(), b.out.Len(), b.short)
	}
}

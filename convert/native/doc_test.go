package native

import (
	"encoding/binary"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

// The files of testdata come from LibreOffice.
func TestOldFilesAreRead(t *testing.T) {
	var wide []string
	for i := range 40 {
		wide = append(wide, "c"+strconv.Itoa(i))
	}
	row := "| " + strings.Join(wide, " | ") + " |\n"

	for file, want := range map[string]string{
		"legacy.doc": "# Besoin\n\nUn texte écrit pour le lien, à 12 € et łódź.\n\n- un\n  - deux\n\n## Lots\n\n" +
			"| Lot | Prix |\n| --- | --- |\n| Toit | 12\\|5 |\n\nEntre.\n\n" +
			row + "|" + strings.Repeat(" --- |", 40) + "\n" + row + "\nFin.\n",
		"legacy.xls": "# legacy\n\n## ancien\n\nBudget\n\n| Poste | Montant | Date |\n| --- | --- | --- |\n| Été | 1234.5 | 2026-01-01 |\n| Toit | | |\n",
	} {
		data, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := converted(t, file, data); err != nil || got != want {
			t.Errorf("%s: %v\ngot  %q\nwant %q", file, err, got, want)
		}

		// A file cut anywhere is refused or read in part.
		for size := 0; size < len(data); size += 1021 {
			_, err := converted(t, file, data[:size])
			if err != nil && !errors.Is(err, ErrUnreadable) {
				t.Errorf("%s cut at %d: %v", file, size, err)
			}
		}
	}
}

// oldDocument makes the streams of a document. Each paragraph has its text, with
// its mark, and its properties, that start with the number of its style.
func oldDocument(flags uint16, notes int, paragraphs ...[2]string) (main, table []byte) {
	const start = 1024
	text, page := "", make([]byte, docPageSize)
	n := len(paragraphs)
	page[docPageSize-1] = byte(n)
	free := docPageSize - 2
	for i, p := range paragraphs {
		binary.LittleEndian.PutUint32(page[4*i:], uint32(start+len(text)))
		text += p[0]
		properties := p[1]
		if len(properties)%2 == 0 {
			properties += "\x00"
		}
		free -= len(properties) + 1
		free -= free % 2
		page[free] = byte((len(properties) + 1) / 2)
		copy(page[free+1:], properties)
		page[4*(n+1)+13*i] = byte(free / 2)
	}
	binary.LittleEndian.PutUint32(page[4*n:], uint32(start+len(text)))

	main = make([]byte, start)
	put := func(at int, value uint32) { binary.LittleEndian.PutUint32(main[at:], value) }
	add := func(at int, part []byte) {
		put(at, uint32(len(table)))
		put(at+4, uint32(len(part)))
		table = append(table, part...)
	}
	binary.LittleEndian.PutUint16(main, 0xa5ec)
	binary.LittleEndian.PutUint16(main[2:], 0xc1)
	binary.LittleEndian.PutUint16(main[0x0a:], flags)
	put(0x4c, uint32(len(text)-notes))
	put(0x50, uint32(notes))
	copy(main[docPageSize:], page)
	main = append(main, text...)

	pieces, _ := binary.Append([]byte{1, 2, 0, 0, 0, 2}, binary.LittleEndian, []uint32{16, 0, uint32(len(text))})
	pieces, _ = binary.Append(pieces, binary.LittleEndian, []uint16{0, start * 2, 0x4000, 0})
	add(0x01a2, pieces)
	runs, _ := binary.Append(nil, binary.LittleEndian, []uint32{start, uint32(start + len(text)), 1})
	add(0x0102, runs)

	// The styles: a text, a heading, a style of one's own over it, and a line of
	// the table of contents.
	style := func(id, parent uint16) []byte {
		std, _ := binary.Append(nil, binary.LittleEndian, []uint16{id, parent<<4 | 1, 0, 0, 0, 1, 'x', 0, 2, 0})

		return append(binary.LittleEndian.AppendUint16(nil, uint16(len(std))), std...)
	}
	sheet, _ := binary.Append(nil, binary.LittleEndian, []uint16{4, 4, 10})
	add(0x00a2, joined(sheet, style(0, docMaxStyles), style(2, 0), style(0xffe, 1), style(docFirstTOC, 0)))

	return main, table
}

func TestOldWordParagraphs(t *testing.T) {
	read := func(main, table []byte) (string, error) {
		w := &textWriter{ctx: t.Context()}
		err := readDOC(main, table, nil, w)

		return w.out.String(), err
	}

	const text, heading, own, contents = "\x00\x00", "\x01\x00", "\x02\x00", "\x03\x00"
	const cell, rowEnd = "\x16\x24\x01", "\x16\x24\x01\x17\x24\x01"

	main, table := oldDocument(0, 5,
		[2]string{"Titre\r", heading},
		[2]string{"Titre 3\r", contents},
		[2]string{"Le mien\r", own},
		[2]string{"Pas un titre\r", own + "\x40\x26\x09"},
		[2]string{"\x13 HYPERLINK \"x\" \x13 AUTRE \x14caché\x15\x14lien\x15 \x93dit\x94\x0bici\x1e\x1f\x01l\xe0\r", text},
		[2]string{"point\r", text + "\x0a\x26\x01\x0b\x46\x02\x00"},
		[2]string{"a\r", text + cell}, [2]string{"b\x07", text + cell}, [2]string{"c\x07", text + cell}, [2]string{"\x07", text + rowEnd},
		// The end of this row says nothing of itself.
		[2]string{"d\x07", text + cell}, [2]string{"e\x07", text + cell}, [2]string{"\x07", text},
		[2]string{"fin\x0c", text},
		[2]string{"note\r", text},
	)
	got, err := read(main, table)
	want := "## Titre\n\n## Le mien\n\nPas un titre\n\nlien “dit” ici-là\n\n  - point\n\n| a b | c |\n| --- | --- |\n| d | e |\n\nfin\n\nnote\n\n"
	if err != nil || got != want {
		t.Errorf("%v\ngot  %q\nwant %q", err, got, want)
	}

	locked, _ := oldDocument(0x0100, 0, [2]string{"x\r", text})
	old, _ := oldDocument(0, 0, [2]string{"x\r", text})
	old[2] = 0x65
	bare, _ := oldDocument(0, 0, [2]string{"x\r", text})
	// The only piece goes past the end of the file.
	broken, places := oldDocument(0, 0, [2]string{"x\r", text})
	places[10] = 0xff
	if got, err := read(broken, places); err == nil || err.Error() != "unreadable document: broken file" {
		t.Errorf("a broken place: %q, %v", got, err)
	}
	// The document says it is longer than its pieces.
	missing, places := oldDocument(0, 0, [2]string{"x\r", text})
	missing[0x4c]++
	if got, err := read(missing, places); err == nil || err.Error() != "unreadable document: broken file" {
		t.Errorf("a missing piece: %q, %v", got, err)
	}
	for want, main := range map[string][]byte{
		"protected by a password": locked, "format too old": old, "broken file": bare,
	} {
		_, err := read(main, nil)
		var fault unreadable
		if !errors.As(err, &fault) || string(fault) != want {
			t.Errorf("want %q, got %v", want, err)
		}
	}

	if _, err := readWord(t.Context(), []byte(`{\rtf1 bonjour}`)); !errors.Is(err, ErrUnreadable) || !strings.HasSuffix(err.Error(), "not a Word 97-2003 document") {
		t.Errorf("another format: %v", err)
	}
}

func FuzzOldWord(f *testing.F) {
	main, table := oldDocument(0, 0, [2]string{"a\x07", "\x00\x00\x16\x24\x01"}, [2]string{"b\r", "\x01\x00"})
	f.Add(main, table)
	f.Fuzz(func(t *testing.T, main, table []byte) {
		w := &textWriter{ctx: t.Context()}
		err := readDOC(main, table, table, w)
		var fault unreadable
		if err != nil && !errors.As(err, &fault) {
			t.Error(err)
		}
	})
}

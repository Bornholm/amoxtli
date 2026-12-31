package native

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/convert"
	"github.com/bornholm/amoxtli/markdown"
)

func archiveOf(t *testing.T, parts map[string]string) []byte {
	t.Helper()

	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, content := range parts {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return out.Bytes()
}

// converted returns the Markdown of a file.
func converted(t *testing.T, name string, data []byte) (string, error) {
	t.Helper()

	r, err := NewConverter().Convert(t.Context(), name, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	defer r.Close()
	text, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}

	return string(text), nil
}

func TestTextsAreRead(t *testing.T) {
	for data, want := range map[string]string{
		"\xef\xbb\xbfune\r\ndeux\n":  "une\ndeux\n",
		"\xe9t\xe9 \x80\n":           "été €\n",
		"# pas un titre\n  ## non\n": "\\# pas un titre\n\\## non\n",
	} {
		if got, err := converted(t, "a.TXT", []byte(data)); err != nil || got != want {
			t.Errorf("%q = %q, %v, want %q", data, got, err, want)
		}
	}
}

// Only a spreadsheet converted in part has metadata.
func TestMetadata(t *testing.T) {
	text, err := converted(t, "a.txt", []byte("---\ntype: code\n---\ntexte\n"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := markdown.Parse([]byte(text))
	if err != nil || len(doc.Metadata()) > 0 {
		t.Errorf("metadata of a text: %v, %v", doc.Metadata(), err)
	}

	rows := strings.Repeat(`<row><c t="str"><v>`+strings.Repeat("a", 30000)+`</v></c><c><v>1</v></c></row>`, 12)
	if text, err = converted(t, "a.xlsx", archiveOf(t, xlsx(rows))); err != nil {
		t.Fatal(err)
	}
	if doc, err = markdown.Parse([]byte(text)); err != nil || doc.Metadata()["truncated"] != true {
		t.Errorf("metadata of a spreadsheet: %v, %v", doc.Metadata(), err)
	}
}

func TestRefusedFiles(t *testing.T) {
	for name, data := range map[string]string{
		"empty.txt": " \n", "binary.txt": "a\x00b", "broken.xlsx": "PK\x03\x04", "text.xls": "a", "text.doc": "a", "empty.xlsx": string(archiveOf(t, xlsx(""))),
	} {
		if text, err := converted(t, name, []byte(data)); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: %q, %v", name, text, err)
		}
	}
	if _, err := converted(t, "a.pdf", nil); !errors.Is(err, convert.ErrNotSupported) {
		t.Errorf("another format: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewConverter().Convert(ctx, "a.xlsx", bytes.NewReader(archiveOf(t, xlsx(`<row><c><v>1</v></c></row>`)))); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestEveryExtensionIsConverted(t *testing.T) {
	for _, ext := range NewConverter().SupportedExtensions() {
		if _, err := converted(t, "a"+ext, nil); errors.Is(err, convert.ErrNotSupported) {
			t.Errorf("%s is not converted", ext)
		}
	}
	routed := convert.NewRouted(NewConverter())
	if !slices.Contains(routed.SupportedExtensions(), ".txt") {
		t.Fatal("no .txt")
	}
	if _, err := routed.Convert(t.Context(), "NOTES.TXT", strings.NewReader("a")); err != nil {
		t.Errorf("extension in capitals: %v", err)
	}
}

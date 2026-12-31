// Package native converts documents to Markdown without any external program:
// spreadsheets, old Word documents and plain text.
//
// It reads the text only. The images are left out, so a converter that keeps
// them, such as convert/libreoffice for .doc, should come first in
// convert.NewRouted when it is available.
package native

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/amoxtli/convert"
	"github.com/pkg/errors"
	"golang.org/x/text/encoding/charmap"
)

const (
	// maxFileBytes bounds a file, and maxTextBytes the text it holds: about
	// 600,000 words.
	maxFileBytes = 64 << 20
	maxTextBytes = 4 << 20
)

// ErrUnreadable is the error of a document that cannot be converted, whatever
// the number of attempts: it is broken, protected by a password, too large or
// empty.
var ErrUnreadable = errors.New("unreadable document")

// unreadable is an ErrUnreadable that says why.
type unreadable string

func (u unreadable) Error() string { return ErrUnreadable.Error() + ": " + string(u) }

func (u unreadable) Is(target error) bool { return target == ErrUnreadable }

const errTooMuchText = unreadable("text too long")

// Converter implements convert.Converter.
type Converter struct{}

// NewConverter returns a converter of .xlsx, .xlsm, .ods, .xls, .doc and .txt
// files.
func NewConverter() *Converter {
	return &Converter{}
}

// SupportedExtensions implements convert.Converter.
func (c *Converter) SupportedExtensions() []string {
	return []string{".xlsx", ".xlsm", ".ods", ".xls", ".doc", ".txt"}
}

// Convert implements convert.Converter. A spreadsheet too large is converted in
// part, and its Markdown starts with a front matter that says truncated: true.
func (c *Converter) Convert(ctx context.Context, filename string, r io.Reader) (io.ReadCloser, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if len(data) > maxFileBytes {
		return nil, errors.WithStack(unreadable("file too large"))
	}

	var text string
	switch extension(filename) {
	case ".txt":
		text, err = readText(data)
	case ".doc":
		text, err = readWord(ctx, data)
	case ".xlsx", ".xlsm", ".ods", ".xls":
		var short bool
		text, short, err = spreadsheet(ctx, filename, data)
		if short && err == nil {
			slog.WarnContext(ctx, "spreadsheet too large, converted in part", slog.String("filename", filename))
			text = "---\ntruncated: true\n---\n\n" + text
		}
	default:
		err = convert.ErrNotSupported
	}

	switch {
	case err != nil:
		return nil, errors.WithStack(err)
	case strings.TrimSpace(text) == "":
		return nil, errors.WithStack(unreadable("no text"))
	case len(text) > maxTextBytes:
		return nil, errors.WithStack(errTooMuchText)
	}

	return io.NopCloser(strings.NewReader(text)), nil
}

func extension(name string) string { return strings.ToLower(path.Ext(name)) }

// title is the heading of a document that has none of its own.
func title(name string) string {
	base := path.Base(strings.ReplaceAll(name, `\`, "/"))

	return "# " + strings.Join(strings.Fields(strings.TrimSuffix(base, path.Ext(base))), " ") + "\n\n"
}

// readText reads a text in UTF-8, or in the encoding old Windows files have.
func readText(data []byte) (string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if bytes.IndexByte(data, 0) >= 0 {
		return "", unreadable("not a text")
	}
	if !utf8.Valid(data) {
		decoded, err := charmap.Windows1252.NewDecoder().Bytes(data)
		if err != nil {
			return "", unreadable("unknown encoding")
		}
		data = decoded
	}

	text := prose(strings.ReplaceAll(string(data), "\r\n", "\n"))
	if strings.HasPrefix(text, "---") {
		// Not a front matter: it would set the metadata of the document.
		text = "\n" + text
	}

	return text, nil
}

// prose keeps a line of plain text from being read as a heading.
func prose(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if trimmed := strings.TrimLeft(line, " "); strings.HasPrefix(trimmed, "#") {
			lines[i] = "\\" + trimmed
		}
	}

	return strings.Join(lines, "\n")
}

var _ convert.Converter = &Converter{}

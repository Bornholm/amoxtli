package native

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"io"
	"strings"

	"github.com/pkg/errors"
)

const (
	// maxPartBytes bounds a part of an office document once unpacked: a small
	// archive may hold gigabytes.
	maxPartBytes = 32 << 20
	// maxNesting bounds the elements inside one another. Real documents stay
	// under a hundred.
	maxNesting = 1000
)

// documentFault turns an error of a reader into what is said of the document:
// everything comes from its bytes.
func documentFault(ctx context.Context, err error) error {
	var fault unreadable
	switch {
	case ctx.Err() != nil:
		return errors.WithStack(ctx.Err())
	case err == nil:
		return nil
	case errors.As(err, &fault):
		return fault
	default:
		return unreadable("broken file")
	}
}

// part opens a part of the archive, nil when it has none of this name.
func part(archive *zip.Reader, name string) (io.ReadCloser, error) {
	for _, file := range archive.File {
		if file.Name == name {
			reader, err := file.Open()

			return reader, errors.WithStack(err)
		}
	}

	return nil, nil
}

// elements reads the XML of a part, one element after the other, and gives
// each to the functions. A start that returns false skips the whole element.
func elements(ctx context.Context, r io.Reader, start func(xml.StartElement) bool, end func(xml.Name), text func([]byte)) error {
	bounded := &io.LimitedReader{R: r, N: maxPartBytes + 1}
	decoder := xml.NewDecoder(bounded)
	depth, count := 0, 0

	for {
		if count++; count%4096 == 0 && ctx.Err() != nil {
			return errors.WithStack(ctx.Err())
		}

		token, err := decoder.Token()
		if bounded.N <= 0 {
			return errTooMuchText
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errors.WithStack(err)
		}

		switch token := token.(type) {
		case xml.StartElement:
			if depth++; depth > maxNesting {
				return unreadable("broken file")
			}
			if !start(token) {
				if err := skip(ctx, decoder, bounded); err != nil {
					return err
				}
				depth--
			}
		case xml.EndElement:
			depth--
			end(token.Name)
		case xml.CharData:
			text(token)
		}
	}
}

// skip reads to the end of the current element. The Skip of the decoder has no
// bound.
func skip(ctx context.Context, decoder *xml.Decoder, bounded *io.LimitedReader) error {
	for depth, count := 1, 1; depth > 0; count++ {
		if count%4096 == 0 && ctx.Err() != nil {
			return errors.WithStack(ctx.Err())
		}

		token, err := decoder.Token()
		if bounded.N <= 0 {
			return errTooMuchText
		}
		if err != nil {
			return errors.WithStack(err)
		}
		switch token.(type) {
		case xml.StartElement:
			if depth++; depth > maxNesting {
				return unreadable("broken file")
			}
		case xml.EndElement:
			depth--
		}
	}

	return nil
}

func attribute(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}

	return ""
}

// eachElement gives each element of a part to a function. It tells whether the
// archive has the part.
func eachElement(ctx context.Context, archive *zip.Reader, name string, start func(xml.StartElement) bool) (bool, error) {
	reader, err := part(archive, name)
	if err != nil || reader == nil {
		return false, err
	}
	defer reader.Close()

	return true, elements(ctx, reader, start, func(xml.Name) {}, func([]byte) {})
}

// mainPart finds the main part of a document of Word or Excel, the usual one
// when the archive does not say.
func mainPart(ctx context.Context, archive *zip.Reader, document string) (string, error) {
	_, err := eachElement(ctx, archive, "_rels/.rels", func(e xml.StartElement) bool {
		if e.Name.Local == "Relationship" && strings.HasSuffix(attribute(e, "Type"), "/officeDocument") {
			document = strings.TrimPrefix(attribute(e, "Target"), "/")
		}

		return true
	})

	return document, err
}

// refuseLocked refuses a document of LibreOffice with a password.
func refuseLocked(ctx context.Context, archive *zip.Reader) error {
	locked := false
	if _, err := eachElement(ctx, archive, "META-INF/manifest.xml", func(e xml.StartElement) bool {
		locked = locked || e.Name.Local == "encryption-data"

		return true
	}); err != nil {
		return err
	}
	if locked {
		return unreadable("protected by a password")
	}

	return nil
}

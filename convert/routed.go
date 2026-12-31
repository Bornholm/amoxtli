package convert

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

type Routed struct {
	supportedExtensions []string
	converters          []Converter
}

// Convert implements Converter. The first converter that supports the extension,
// whatever its case, converts the file: its error is final.
func (c *Routed) Convert(ctx context.Context, filename string, r io.Reader) (io.ReadCloser, error) {
	ext := filepath.Ext(filename)
	for _, c := range c.converters {
		if !slices.ContainsFunc(c.SupportedExtensions(), func(s string) bool { return strings.EqualFold(s, ext) }) {
			continue
		}

		readCloser, err := c.Convert(ctx, filename, r)
		if err != nil {
			return nil, errors.WithStack(err)
		}

		return readCloser, nil
	}

	return nil, errors.WithStack(ErrNotSupported)
}

// SupportedExtensions implements Converter. The extensions are in lower case.
func (c *Routed) SupportedExtensions() []string {
	return c.supportedExtensions
}

func NewRouted(converters ...Converter) *Routed {
	supportedExtensions := make([]string, 0)
	for _, c := range converters {
		for _, ext := range c.SupportedExtensions() {
			supportedExtensions = append(supportedExtensions, strings.ToLower(ext))
		}
	}

	return &Routed{
		supportedExtensions: supportedExtensions,
		converters:          converters,
	}
}

var _ Converter = &Routed{}

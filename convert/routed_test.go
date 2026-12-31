package convert

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/pkg/errors"
)

type fakeConverter struct {
	name       string
	extensions []string
	err        error
}

func (c fakeConverter) SupportedExtensions() []string { return c.extensions }

func (c fakeConverter) Convert(context.Context, string, io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(c.name)), c.err
}

func TestRouted(t *testing.T) {
	failure := errors.New("failure")
	routed := NewRouted(
		fakeConverter{name: "first", extensions: []string{".PDF", ".doc"}},
		fakeConverter{name: "failing", extensions: []string{".odt"}, err: failure},
		fakeConverter{name: "last", extensions: []string{".doc", ".txt", ".odt"}},
	)

	if got, want := routed.SupportedExtensions(), []string{".pdf", ".doc", ".odt", ".doc", ".txt", ".odt"}; !slices.Equal(got, want) {
		t.Errorf("extensions: got %v, want %v", got, want)
	}

	for filename, want := range map[string]string{
		"a.pdf": "first", "a.PDF": "first", "a.doc": "first", "A.DOC": "first", "a.TXT": "last",
	} {
		r, err := routed.Convert(t.Context(), filename, strings.NewReader(""))
		if err != nil {
			t.Errorf("%s: %+v", filename, err)
			continue
		}
		if got, _ := io.ReadAll(r); string(got) != want {
			t.Errorf("%s: converted by %q, want %q", filename, got, want)
		}
	}

	if _, err := routed.Convert(t.Context(), "a.odt", strings.NewReader("")); !errors.Is(err, failure) {
		t.Errorf("the error of the first converter is final: got %v", err)
	}
	if _, err := routed.Convert(t.Context(), "a.zip", strings.NewReader("")); !errors.Is(err, ErrNotSupported) {
		t.Errorf("unknown extension: got %v", err)
	}
}

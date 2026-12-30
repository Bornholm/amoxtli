package bleve

import (
	"slices"

	"github.com/bornholm/amoxtli/internal/lang"
	"github.com/pkg/errors"
)

// Options configures an Index.
type Options struct {
	// Languages are the ISO 639-1 codes of the languages the indexed texts are
	// written in, see WithLanguages.
	Languages []string
}

// OptionFunc sets an option of an Index.
type OptionFunc func(opts *Options)

// WithLanguages tells which languages the indexed texts are written in, as ISO
// 639-1 codes ("fr", "en"). The language of a query of a few words cannot be
// told for sure: it is then the likeliest of these ones, and its stop words are
// left out of the search. Without it, "plan de charge" is taken for Norwegian
// and matches every French text on "de".
//
// OpenOrCreate refuses a code that CheckLanguages does not know, while NewIndex
// ignores it. Norwegian is "nb" or "nn". The stop words of a language bleve has
// no analyzer for here, such as Japanese, are still searched for.
//
// It only changes the queries: the indexed texts need not be indexed again.
func WithLanguages(codes ...string) OptionFunc {
	return func(opts *Options) {
		opts.Languages = codes
	}
}

func newOptions(funcs ...OptionFunc) *Options {
	opts := &Options{}
	for _, fn := range funcs {
		fn(opts)
	}
	return opts
}

// CheckLanguages returns an error when a code is not one WithLanguages can use.
func CheckLanguages(codes ...string) error {
	if i := slices.IndexFunc(codes, func(code string) bool { return !lang.Known(code) }); i >= 0 {
		return errors.Errorf("unknown language %q, expected an ISO 639-1 code such as \"fr\"", codes[i])
	}
	return nil
}

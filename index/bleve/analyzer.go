package bleve

import (
	"bytes"
	"slices"
	"strings"

	"github.com/bornholm/amoxtli/internal/lang"

	"github.com/blevesearch/bleve/v2/analysis"
	"github.com/blevesearch/bleve/v2/analysis/char/asciifolding"
	"github.com/blevesearch/bleve/v2/analysis/lang/en"
	"github.com/blevesearch/bleve/v2/registry"
	"github.com/pkg/errors"

	_ "github.com/blevesearch/bleve/v2/analysis/lang/ar"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/bg"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/ca"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/cjk"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/ckb"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/cs"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/da"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/de"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/el"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/es"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/eu"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/fa"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/fi"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/fr"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/ga"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/gl"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/hi"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/hu"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/hy"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/id"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/in"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/it"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/nl"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/no"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/pt"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/ro"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/ru"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/sv"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/tr"
)

const (
	// AnalyzerDynamicLang analyzes the indexed texts with the analyzer of each
	// language they are written in, and with the default one (English) as a
	// common ground: a short query is often attributed to the wrong language,
	// and would share no term with the documents otherwise.
	AnalyzerDynamicLang = "dynamiclang"
	// AnalyzerDynamicLangQuery is AnalyzerDynamicLang for the queries. The
	// default analyzer only knows its own stop words, so it brings back those
	// the analyzer of the detected language removed: a French question would
	// match any French text on "de" or "la". They are dropped here rather than
	// at indexing, which would require existing corpora to be reindexed.
	AnalyzerDynamicLangQuery = "dynamiclangquery"
)

type DetectLangAppendCharFilter struct {
	defaultLang string
	// languages are those a text too short for the detection is written in, any
	// when empty.
	languages []string
}

func (c *DetectLangAppendCharFilter) Filter(input []byte) []byte {
	langs := lang.DetectAllAmong(string(input), lang.MaxDetected, c.languages)

	hasDefLang := slices.Contains(langs, c.defaultLang)
	if !hasDefLang {
		langs = append(langs, c.defaultLang)
	}

	input = append(input, []byte(";"+strings.Join(langs, ","))...)
	return input
}

var germanSpecialReplacer = strings.NewReplacer(
	"ä", "ae",
	"Ä", "AE",
	"ö", "oe",
	"Ö", "OE",
	"ü", "ue",
	"Ü", "UE",
	"ß", "ss",
	"ẞ", "SS",
)

type GermanSpecialTokenFilter struct {
}

func (c *GermanSpecialTokenFilter) Filter(ts analysis.TokenStream) analysis.TokenStream {
	var output bytes.Buffer
	for _, t := range ts {
		germanSpecialReplacer.WriteString(&output, string(t.Term))
		newTerm := output.Bytes()
		t.Term = make([]byte, len(newTerm))
		copy(t.Term, newTerm)
		output.Reset()
	}
	return ts
}

type DynamicLangTokenizer struct {
	cache           *registry.Cache
	defaultLang     string
	defaultAnalyzer analysis.Analyzer
	// dropStopWords removes from the output of each analyzer the stop words of
	// the other detected languages.
	dropStopWords bool
}

func (d *DynamicLangTokenizer) Tokenize(input []byte) analysis.TokenStream {
	beg := bytes.LastIndexByte(input, ';')
	if beg >= 0 {
		langPart := input[beg+1:]
		input = input[:beg]
		langs := strings.Split(string(langPart), ",")
		var ts, all analysis.TokenStream
		for _, lang := range langs {
			analyzer, err := d.cache.AnalyzerNamed(lang)
			if err != nil {
				continue
			}
			tokens := analyzer.Analyze(input)
			if d.dropStopWords {
				all = append(all, tokens...)
				tokens = d.withoutStopWords(input, tokens, lang, langs)
			}
			ts = append(ts, tokens...)
		}
		if len(ts) == 0 {
			// Nothing but stop words: they are all there is to search for, and
			// some are words of their own ("été").
			return all
		}
		return ts
	}
	return d.defaultAnalyzer.Analyze(input)
}

// withoutStopWords returns the tokens of the analyzer of lang which are not a
// stop word of another of langs. The stop words of the default language are left
// alone: it is always one of langs, even when the text has none of it, and "an"
// is a word in French. The words are read from input, since the terms are
// stemmed.
func (d *DynamicLangTokenizer) withoutStopWords(input []byte, tokens analysis.TokenStream, lang string, langs []string) analysis.TokenStream {
	type wordLists struct {
		stopWords, articles analysis.TokenMap
	}

	var others []wordLists
	for _, other := range langs {
		if other == lang || other == d.defaultLang {
			continue
		}
		// Not every language has a list of stop words, and few have articles
		// to elide. A nil list holds no word.
		stopWords, err := d.cache.TokenMapNamed("stop_" + other)
		if err != nil {
			continue
		}
		articles, _ := d.cache.TokenMapNamed("articles_" + other)
		others = append(others, wordLists{stopWords: stopWords, articles: articles})
	}

	kept := make(analysis.TokenStream, 0, len(tokens))
	for _, t := range tokens {
		word := strings.ToLower(string(input[t.Start:t.End]))
		// The other tokenizers keep the elisions in one word: "c'est", "d'une".
		// Only an article is elided: the "s" of "Tesla's" is not a word.
		article, elided, _ := strings.Cut(strings.ReplaceAll(word, "’", "'"), "'")

		if !slices.ContainsFunc(others, func(l wordLists) bool {
			return l.stopWords[word] || l.articles[article] && l.stopWords[elided]
		}) {
			kept = append(kept, t)
		}
	}

	return kept
}

type AsciiFoldingTokenFilter struct {
	asciifoldingCharFilter analysis.CharFilter
}

func (tf *AsciiFoldingTokenFilter) Filter(ts analysis.TokenStream) analysis.TokenStream {
	for _, t := range ts {
		t.Term = tf.asciifoldingCharFilter.Filter(t.Term)
	}
	return ts
}

func init() {
	registry.RegisterCharFilter("detectlangappend", func(config map[string]interface{}, cache *registry.Cache) (analysis.CharFilter, error) {
		if dLang, ok := config["default_lang"].(string); ok {
			return &DetectLangAppendCharFilter{defaultLang: dLang}, nil
		}
		return &DetectLangAppendCharFilter{defaultLang: en.AnalyzerName}, nil
	})

	registry.RegisterTokenFilter("germanspecialtokenfilter", func(config map[string]interface{}, cache *registry.Cache) (analysis.TokenFilter, error) {
		return &GermanSpecialTokenFilter{}, nil
	})

	registry.RegisterTokenFilter("asciifoldingtokenfilter", func(config map[string]interface{}, cache *registry.Cache) (analysis.TokenFilter, error) {
		asciifoldingCharFilter, err := cache.CharFilterNamed(asciifolding.Name)
		if err != nil {
			return nil, err
		}
		return &AsciiFoldingTokenFilter{asciifoldingCharFilter: asciifoldingCharFilter}, nil
	})

	registry.RegisterTokenizer("dynamiclangtokenizer", dynamicLangTokenizer(false))
	registry.RegisterTokenizer("dynamiclangquerytokenizer", dynamicLangTokenizer(true))

	registry.RegisterAnalyzer(AnalyzerDynamicLang, dynamicLangAnalyzer("dynamiclangtokenizer"))
	registry.RegisterAnalyzer(AnalyzerDynamicLangQuery, dynamicLangAnalyzer("dynamiclangquerytokenizer"))
}

// newQueryAnalyzer returns the analyzer of the queries on texts written in some
// languages.
func newQueryAnalyzer(languages []string) (analysis.Analyzer, error) {
	named, err := registry.NewCache().AnalyzerNamed(AnalyzerDynamicLangQuery)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	analyzer, ok := named.(*analysis.DefaultAnalyzer)
	if !ok {
		return nil, errors.Errorf("unexpected analyzer %T", named)
	}
	analyzer.CharFilters = []analysis.CharFilter{
		&DetectLangAppendCharFilter{defaultLang: en.AnalyzerName, languages: languages},
	}

	return analyzer, nil
}

func dynamicLangTokenizer(dropStopWords bool) registry.TokenizerConstructor {
	return func(config map[string]interface{}, cache *registry.Cache) (analysis.Tokenizer, error) {
		defaultLang := en.AnalyzerName
		if dLang, ok := config["default_lang"].(string); ok {
			defaultLang = dLang
		}

		defaultAnalyzer, err := cache.AnalyzerNamed(defaultLang)
		if err != nil {
			defaultLang = en.AnalyzerName
			defaultAnalyzer, _ = cache.AnalyzerNamed(defaultLang)
		}

		return &DynamicLangTokenizer{
			cache:           cache,
			defaultLang:     defaultLang,
			defaultAnalyzer: defaultAnalyzer,
			dropStopWords:   dropStopWords,
		}, nil
	}
}

func dynamicLangAnalyzer(tokenizer string) registry.AnalyzerConstructor {
	return func(config map[string]interface{}, cache *registry.Cache) (analysis.Analyzer, error) {
		detectLangAppendCharFilter, err := cache.CharFilterNamed("detectlangappend")
		if err != nil {
			return nil, err
		}

		dynamicLangTokenizer, err := cache.TokenizerNamed(tokenizer)
		if err != nil {
			return nil, err
		}

		germanSpecialTokenFilter, err := cache.TokenFilterNamed("germanspecialtokenfilter")
		if err != nil {
			return nil, err
		}

		asciiFoldingTokenFilter, err := cache.TokenFilterNamed("asciifoldingtokenfilter")
		if err != nil {
			return nil, err
		}

		rv := analysis.DefaultAnalyzer{
			CharFilters: []analysis.CharFilter{
				detectLangAppendCharFilter,
			},
			Tokenizer: dynamicLangTokenizer,
			TokenFilters: []analysis.TokenFilter{
				germanSpecialTokenFilter,
				asciiFoldingTokenFilter,
			},
		}

		return &rv, nil
	}
}

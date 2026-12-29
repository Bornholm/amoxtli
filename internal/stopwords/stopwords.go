// Package stopwords tells the words too common to name anything, without the
// analyzers of a search engine.
package stopwords

import (
	_ "embed"
	"strings"
	"sync"
)

// The words of the Snowball lists for English, French, German, Spanish, Italian,
// Dutch and Portuguese (https://snowballstem.org, BSD license), split on
// apostrophes. The language of a question is too short to be detected reliably:
// they are looked for all together.
//
//go:embed words.txt
var list string

var words = sync.OnceValue(func() map[string]struct{} {
	set := map[string]struct{}{}
	for word := range strings.FieldsSeq(list) {
		set[word] = struct{}{}
	}
	return set
})

// Contains reports whether a word, in lower case, is a stop word.
func Contains(word string) bool {
	_, exists := words()[word]
	return exists
}

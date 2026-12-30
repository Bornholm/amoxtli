package bleve

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/blevesearch/bleve/v2"
	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/internal/lang"
	"github.com/pkg/errors"
)

func TestQueryAnalyzerDropsStopWords(t *testing.T) {
	mapping := IndexMapping()

	for _, tc := range []struct {
		name  string
		query string
		// langs are the languages the query is attributed to, right or wrong.
		langs []string
		want  []string
	}{
		{
			name:  "French",
			query: "Quelle est la durée de validité de la carte à puce ?",
			langs: []string{"fr"},
			want:  []string{"dure", "validit", "cart", "puce", "dure", "validite", "cart", "puce"},
		},
		{
			name:  "Elisions",
			query: "Qu’est-ce que c'est que l'état d'une société pour les entreprises ?",
			langs: []string{"fr"},
			want:  []string{"etat", "societ", "entrepris", "l'etat", "societe", "entrepris"},
		},
		{
			name:  "English",
			query: "What is the validity period of the smart card?",
			langs: []string{"en"},
			want:  []string{"valid", "period", "smart", "card"},
		},
		{
			name:  "German and English equally likely",
			query: "What award has Marlee Matlin won?",
			langs: []string{"de", "en"},
			want:  []string{"what", "award", "has", "marle", "matlin", "won", "award", "marle", "matlin", "won"},
		},
		{
			name:  "Only stop words",
			query: "pour les",
			langs: []string{"fr"},
			want:  []string{"pour", "le"},
		},
		{
			name:  "English possessive taken for French",
			query: "What did Tesla's design not need?",
			langs: []string{"fr"},
			want:  []string{"what", "did", "tesla'", "design", "not", "need", "tesla", "design", "need"},
		},
		{
			name: "French and German",
			query: "Comment configurer la durée de validité des sessions de la passerelle ?\n\n" +
				"Wie kann ich die Gültigkeitsdauer der Sitzungen in unserer Umgebung ändern?",
			langs: []string{"de", "fr"},
			want: []string{
				"comment", "configur", "dure", "validite", "session", "passerell", "gultigkeitsdau", "sitzung", "uns", "umgebung", "and",
				"coment", "configur", "dure", "validit", "sesion", "paserel", "gueltigkeitsdau", "sitzungen", "unser", "umgebung", "aendern",
				"comment", "configur", "dure", "validite", "session", "passerel", "gueltigkeitsdau", "sitzungen", "unser", "umgebung", "aendern",
			},
		},
		{
			name: "Elisions in French and German",
			query: "Quel est l'état d'une société pour les entreprises qu'elle contrôle ?\n\n" +
				"Wie kann ich die Gültigkeitsdauer der Sitzungen in unserer Umgebung ändern?",
			langs: []string{"de", "fr"},
			want: []string{
				"l'etat", "societe", "entrepris", "control", "gultigkeitsdau", "sitzung", "uns", "umgebung", "and",
				"etat", "societ", "entrepris", "control", "gueltigkeitsdau", "sitzungen", "unser", "umgebung", "aendern",
				"l'etat", "societe", "entrepris", "control", "gueltigkeitsdau", "sitzungen", "unser", "umgebung", "aendern",
			},
		},
		{
			name: "Only stop words in French and German",
			query: "Nous avons été avec vous, vous serez sans nous pour cette même.\n\n" +
				"Wir haben das nicht mit euch, und wir wollen das auch nicht ohne sie.",
			langs: []string{"de", "fr"},
			want: []string{
				"nous", "avon", "ete", "avec", "vous", "vous", "serez", "san", "nous", "pour", "cett", "mem",
				"wir", "haben", "das", "nicht", "mit", "euch", "und", "wir", "wolen", "das", "auch", "nicht", "ohne", "sie",
				"nou", "avon", "ete", "avec", "vou", "vou", "serez", "san", "nou", "pour", "cett", "meme",
				"wir", "haben", "da", "nicht", "mit", "euch", "und", "wir", "wollen", "da", "auch", "nicht", "ohn", "sie",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if langs := lang.DetectAll(tc.query, lang.MaxDetected); !slices.Equal(langs, tc.langs) {
				t.Fatalf("languages of %q = %q, want %q", tc.query, langs, tc.langs)
			}

			var got []string
			for _, token := range mapping.AnalyzerNamed(AnalyzerDynamicLangQuery).Analyze([]byte(tc.query)) {
				got = append(got, string(token.Term))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("terms of %q = %q, want %q", tc.query, got, tc.want)
			}
		})
	}
}

func TestSearchIgnoresStopWords(t *testing.T) {
	memIndex, err := bleve.NewMemOnly(IndexMapping())
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer memIndex.Close()

	for id, content := range map[string]string{
		"factures": "La conservation des factures est de dix ans après la clôture.",
		"cantine":  "Le menu de la cantine est affiché à la porte de la salle de pause, à côté de la machine à café.",
	} {
		if err := memIndex.Index(id, map[string]any{
			"_type":   "resource",
			"content": content,
			"source":  "https://example.net/" + id,
		}); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
	}

	for query, want := range map[string][]string{
		"Quelle est la durée de validité de la carte à puce ?": nil,
		"Combien de temps faut-il garder les factures ?":       {"https://example.net/factures"},
	} {
		results, err := NewIndex(memIndex).Search(t.Context(), query, index.SearchOptions{MaxResults: 5})
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}

		var got []string
		for _, r := range results {
			got = append(got, r.Source.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("sources of %q = %v, want %v", query, got, want)
		}
	}
}

// The language of a few words is not detected for sure: it has to be told.
func TestSearchWithLanguages(t *testing.T) {
	memIndex, err := bleve.NewMemOnly(IndexMapping())
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer memIndex.Close()

	for id, content := range map[string]string{
		"toit":    "Le toit de la mairie a été refait par une entreprise de couverture.",
		"contrat": "Le contrat de travail précise le délai de prévenance et la liste des tâches.",
		"roof":    "The roof of the town hall was repaired by a local company.",
	} {
		if err := memIndex.Index(id, map[string]any{
			"_type":   "resource",
			"content": content,
			"source":  "https://example.net/" + id,
		}); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
	}

	search := func(query string, funcs ...OptionFunc) map[string]float64 {
		t.Helper()
		results, err := NewIndex(memIndex, funcs...).Search(t.Context(), query, index.SearchOptions{MaxResults: 5})
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		got := map[string]float64{}
		for _, r := range results {
			got[strings.TrimPrefix(r.Source.Path, "/")] = r.Score
		}
		return got
	}

	for query, want := range map[string][]string{
		"plan de charge":    {},
		"liste des élus":    {"contrat"},
		"délai de préavis":  {"contrat"},
		"budget de la cave": {},
		"toit de la gare":   {"toit"},
		"roof of the barn":  {"roof"},
		// Nothing but stop words: they are searched for.
		"de la":  {"contrat", "toit"},
		"":       {},
		"zzz qq": {},
	} {
		got := search(query, WithLanguages("fr", "en"))
		if sources := slices.Sorted(maps.Keys(got)); !slices.Equal(sources, want) {
			t.Errorf("sources of %q = %v, want %v", query, sources, want)
		}
	}

	// The case the option is for.
	if got := search("plan de charge"); len(got) != 2 {
		t.Errorf("expected the French texts without the option, got %v", got)
	}

	// Nothing else changes, scores included.
	const query = "Quelle entreprise a refait le toit de la mairie ?"
	if want, got := search(query), search(query, WithLanguages("fr", "en")); len(want) == 0 || !maps.Equal(got, want) {
		t.Errorf("results of %q = %v, want %v", query, got, want)
	}
}

// The searches share the analyzer of the queries. Only the race detector sees
// the failure.
func TestSearchWithLanguagesConcurrently(t *testing.T) {
	memIndex, err := bleve.NewMemOnly(IndexMapping())
	if err != nil {
		t.Fatalf("%+v", errors.WithStack(err))
	}
	defer memIndex.Close()
	idx := NewIndex(memIndex, WithLanguages("fr", "en"))

	var wg sync.WaitGroup
	for range 8 {
		for _, query := range []string{"plan de charge", "roof of the barn", "liste des élus"} {
			wg.Go(func() {
				if _, err := idx.Search(t.Context(), query, index.SearchOptions{}); err != nil {
					t.Errorf("%+v", errors.WithStack(err))
				}
			})
		}
	}
	wg.Wait()
}

func TestOpenOrCreateRefusesUnknownLanguages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.bleve")
	if _, err := OpenOrCreate(t.Context(), path, WithLanguages("fr", "french")); err == nil || !strings.Contains(err.Error(), "french") {
		t.Errorf("unexpected error: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the index was created: %v", err)
	}

	// Each way to open an index keeps the languages: new, then existing.
	for range 2 {
		idx, err := OpenOrCreate(t.Context(), path, WithLanguages("fr"))
		if err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
		if !slices.Equal(idx.languages, []string{"fr"}) {
			t.Errorf("languages = %v", idx.languages)
		}
		if err := idx.Close(); err != nil {
			t.Fatalf("%+v", errors.WithStack(err))
		}
	}
}

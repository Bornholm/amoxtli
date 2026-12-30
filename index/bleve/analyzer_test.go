package bleve

import (
	"slices"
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

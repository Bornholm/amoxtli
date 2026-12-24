package bleve

import (
	"slices"
	"testing"

	"github.com/blevesearch/bleve/v2"
	"github.com/bornholm/amoxtli/index"
	"github.com/pkg/errors"
)

func TestQueryAnalyzerDropsStopWords(t *testing.T) {
	mapping := IndexMapping()

	for _, tc := range []struct {
		name  string
		query string
		want  []string
	}{
		{
			name:  "French",
			query: "Quelle est la durée de validité de la carte à puce ?",
			want:  []string{"dure", "validit", "cart", "puce", "dure", "validite", "cart", "puce"},
		},
		{
			name:  "Elisions",
			query: "Qu’est-ce que c'est que l'état d'une société pour les entreprises ?",
			want:  []string{"etat", "societ", "entrepris", "l'etat", "societe", "entrepris"},
		},
		{
			name:  "English",
			query: "What is the validity period of the smart card?",
			want:  []string{"valid", "period", "smart", "card"},
		},
		{
			name:  "Only stop words",
			query: "pour les",
			want:  []string{"pour", "le"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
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

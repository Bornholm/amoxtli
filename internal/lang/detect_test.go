package lang

import (
	"slices"
	"strings"
	"testing"
)

const (
	frenchText = `La recherche documentaire hybride combine un canal lexical et un canal
sémantique. Le premier retrouve les termes exacts de la requête, le second
rapproche les formulations différentes d'une même idée. Leur fusion donne un
rappel supérieur à celui de chacun pris isolément.`

	englishText = `Hybrid document retrieval combines a lexical channel and a semantic one.
The former recovers the exact terms of the query, the latter brings together
different phrasings of the same idea. Fusing them yields a recall higher than
either taken on its own.`
)

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		name         string
		text         string
		wantCode     string
		wantReliable bool
	}{
		{name: "French", text: frenchText, wantCode: "fr", wantReliable: true},
		{name: "English", text: englishText, wantCode: "en", wantReliable: true},
		{name: "Empty", text: "", wantCode: "", wantReliable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, reliable := Detect(tc.text)

			if reliable != tc.wantReliable {
				t.Errorf("Detect(%q) reliable: got %v, want %v", tc.name, reliable, tc.wantReliable)
			}

			// The code of an unreliable detection is meaningless, only the
			// flag is part of the contract.
			if tc.wantReliable && code != tc.wantCode {
				t.Errorf("Detect(%q) code: got %q, want %q", tc.name, code, tc.wantCode)
			}
		})
	}
}

// TestDetectShortTextIsUnreliable pins the reason Detect returns a boolean at
// all: a query-sized input is not enough for a verdict, and callers recording
// the result must not treat the guess as fact.
func TestDetectShortTextIsUnreliable(t *testing.T) {
	if _, reliable := Detect("hello"); reliable {
		t.Error("Detect(\"hello\"): got reliable, want unreliable")
	}
}

// The detector picks any of the languages that are equally likely, and not
// always the same: neither may the callers see. The texts are ties with the
// profiles of whatlanggo v1.0.1.
func TestDetectTies(t *testing.T) {
	for text, want := range map[string][]string{
		"What award has Marlee Matlin won?":         {"de", "en"},
		"Who was Tesla's nephew?":                   {"es", "lt"},
		"What did mlolongo system lead to?":         {"af", "pt"},
		"Who assembles the authors' contributions?": {"en", "fr"},
		// Along with languages that have no ISO 639-1 code.
		"addition": {"en"},
		"paléo":    {"tl"},
	} {
		for range 200 {
			if langs := DetectAll(text, 0); !slices.Equal(langs, want) {
				t.Fatalf("DetectAll(%q) = %v, want %v", text, langs, want)
			}
			if code, reliable := Detect(text); code != want[0] || reliable {
				t.Fatalf("Detect(%q) = %s, %v, want %s, unreliable", text, code, reliable, want[0])
			}
		}

		if langs := DetectAll(text, 1); !slices.Equal(langs, want[:1]) {
			t.Errorf("DetectAll(%q, 1) = %v, want %v", text, langs, want[:1])
		}
	}

	// Not a tie: no language at all.
	if langs := DetectAll("123", 0); !slices.Equal(langs, []string{""}) {
		t.Errorf("DetectAll(\"123\") = %q", langs)
	}
}

func TestDetectAllAmong(t *testing.T) {
	for _, tc := range []struct {
		text      string
		languages []string
		want      []string
	}{
		{"plan de charge", nil, []string{"nn"}},
		{"plan de charge", []string{"fr", "en"}, []string{"fr"}},
		{"liste des élus", []string{"fr", "en"}, []string{"fr"}},
		{"délai de préavis", []string{"fr", "en"}, []string{"fr"}},
		{"plan de charge", []string{"fr"}, []string{"fr"}},
		{"terms of service", []string{"fr", "en"}, []string{"en"}},
		// Equally likely, among others or not.
		{"Who assembles the authors' contributions?", []string{"de", "en", "fr"}, []string{"en", "fr"}},
		{"Who assembles the authors' contributions?", []string{"de", "fr"}, []string{"fr"}},
		// Decidable: the languages are not needed.
		{englishText, []string{"fr"}, []string{"en"}},
		{englishText + "\n\n" + frenchText, []string{"de"}, []string{"fr", "en"}},
		// Not in the script of these languages, or not known.
		{"план", []string{"fr", "en"}, DetectAll("план", 0)},
		{"plan de charge", []string{"xx"}, []string{"nn"}},
		{"", []string{"fr"}, nil},
	} {
		for range 20 {
			if got := DetectAllAmong(tc.text, 0, tc.languages); !slices.Equal(got, tc.want) {
				t.Errorf("DetectAllAmong(%.40q, %v) = %v, want %v", tc.text, tc.languages, got, tc.want)
				break
			}
		}
	}
}

func TestKnown(t *testing.T) {
	for code, want := range map[string]bool{"fr": true, "en": true, "": false, "fra": false, "xx": false} {
		if got := Known(code); got != want {
			t.Errorf("Known(%q) = %v", code, got)
		}
	}
}

func TestDetectAll(t *testing.T) {
	t.Run("MixedText", func(t *testing.T) {
		langs := DetectAll(frenchText+"\n\n"+englishText, 0)

		for _, want := range []string{"fr", "en"} {
			if !slices.Contains(langs, want) {
				t.Errorf("DetectAll(mixed) = %v, want it to contain %q", langs, want)
			}
		}
	})

	// Detecting on the whole text scores a French/English blend at ~0.48
	// confidence — "unreliable" — and reports neither language. Per-paragraph
	// detection is what keeps a bilingual document from falling back to a
	// single default analyzer.
	t.Run("MixedTextDoesNotCollapseToUnreliable", func(t *testing.T) {
		langs := DetectAll(frenchText+"\n\n"+englishText, 0)

		if len(langs) != 2 {
			t.Errorf("DetectAll(mixed) = %v, want exactly the two languages present", langs)
		}
	})

	t.Run("Empty", func(t *testing.T) {
		if langs := DetectAll("", 0); langs != nil {
			t.Errorf("DetectAll(\"\") = %v, want nil", langs)
		}
	})

	// The dominant language is the one with the most text, not the one that
	// happens to come first.
	t.Run("OrderedByVolume", func(t *testing.T) {
		langs := DetectAll(englishText+"\n\n"+strings.Repeat(frenchText+"\n\n", 3), 0)

		if len(langs) == 0 || langs[0] != "fr" {
			t.Errorf("DetectAll(mostly fr) = %v, want French first", langs)
		}
	})

	// A short field is below the per-segment threshold, but the caller still
	// needs an analyzer for it.
	t.Run("ShortTextStillYieldsAGuess", func(t *testing.T) {
		if langs := DetectAll("Bonjour le monde", 0); len(langs) != 1 {
			t.Errorf("DetectAll(short) = %v, want a single best guess", langs)
		}
	})

	t.Run("HonoursMax", func(t *testing.T) {
		// A text mixing enough languages that the iterative walk keeps
		// finding reliable results past the cap.
		text := strings.Join([]string{frenchText, englishText}, "\n\n")

		if langs := DetectAll(text, 1); len(langs) != 1 {
			t.Errorf("DetectAll(mixed, 1) = %v, want a single language", langs)
		}
	})

	t.Run("DefaultsToMaxDetected", func(t *testing.T) {
		if langs := DetectAll(frenchText, -1); len(langs) > MaxDetected {
			t.Errorf("DetectAll(fr, -1) returned %d languages, want at most %d", len(langs), MaxDetected)
		}
	})
}

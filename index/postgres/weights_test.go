package postgres

import (
	"math"
	"slices"
	"testing"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/genai/llm"
)

func TestLegWeightsDefaultToEqual(t *testing.T) {
	opts := NewOptions()
	if opts.FullTextWeight != 1 || opts.VectorWeight != 1 {
		t.Errorf("default weights = %v / %v, want 1 / 1", opts.FullTextWeight, opts.VectorWeight)
	}
}

func TestWithLegWeightsRejectsNonsense(t *testing.T) {
	for _, tc := range []struct{ ft, vec float64 }{
		{-1, 1}, {1, -0.5}, {0, 0},
		{math.NaN(), 1}, {1, math.NaN()}, {math.Inf(1), 1}, {1, math.Inf(1)}, {math.Inf(-1), 1},
	} {
		opts := NewOptions(WithLegWeights(tc.ft, tc.vec))
		if opts.FullTextWeight != 1 || opts.VectorWeight != 1 {
			t.Errorf("WithLegWeights(%v, %v) gave %v / %v, want the defaults kept",
				tc.ft, tc.vec, opts.FullTextWeight, opts.VectorWeight)
		}
	}
	opts := NewOptions(WithLegWeights(0.3, 0.7))
	if opts.FullTextWeight != 0.3 || opts.VectorWeight != 0.7 {
		t.Errorf("WithLegWeights(0.3, 0.7) gave %v / %v", opts.FullTextWeight, opts.VectorWeight)
	}
}

func TestActiveLegs(t *testing.T) {
	for _, tc := range []struct {
		name             string
		embeddings       bool
		ft, vec          float64
		wantFT, wantVect bool
	}{
		{"default", true, 1, 1, true, true},
		{"vector only", true, 0, 1, false, true},
		{"full-text only", true, 1, 0, true, false},
		{"no embeddings", false, 1, 1, true, false},
		{"no embeddings, zero full-text weight", false, 0, 1, true, false},
	} {
		var client llm.Client
		if tc.embeddings {
			client = &stubEmbedder{}
		}
		i := NewIndex(nil, client, WithLegWeights(tc.ft, tc.vec))
		if ft, vec := i.activeLegs(); ft != tc.wantFT || vec != tc.wantVect {
			t.Errorf("%s: full-text %v, vector %v, want %v, %v", tc.name, ft, vec, tc.wantFT, tc.wantVect)
		}
	}
}

// order returns the sources of the fused hits, best first.
func order(t *testing.T, hits []index.Hit) []string {
	t.Helper()
	res, err := index.AggregateHits(hits, 10)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range res {
		out = append(out, r.Source.String())
	}
	return out
}

func legs() (fts, vec []chunkHit) {
	hit := func(id int64, src string) chunkHit {
		return chunkHit{ID: id, Source: "doc://" + src, SectionID: src}
	}
	// The full-text leg prefers a, the vector leg b; c is second in both.
	fts = []chunkHit{hit(1, "a"), hit(3, "c"), hit(2, "b")}
	vec = []chunkHit{hit(2, "b"), hit(3, "c"), hit(1, "a")}
	return fts, vec
}

// Equal weights, whatever their scale, must keep the order of the unweighted
// fusion every index ran before the option existed.
func TestFuseEqualWeightsKeepTheUnweightedOrder(t *testing.T) {
	fts, vec := legs()
	want := order(t, (&Index{fullTextWeight: 1, vectorWeight: 1}).fuse(fts, vec))
	got := order(t, (&Index{fullTextWeight: 0.5, vectorWeight: 0.5}).fuse(fts, vec))
	if !slices.Equal(got, want) {
		t.Errorf("0.5 / 0.5 gives %v, 1 / 1 gives %v", got, want)
	}
	for _, h := range (&Index{fullTextWeight: 1, vectorWeight: 1}).fuse(fts, vec) {
		if h.Source == "doc://c" && h.Score != 2.0/62 {
			t.Errorf("c, second in both legs, scores %v, want 2/62", h.Score)
		}
	}
}

func TestFuseFollowsTheHeavierLeg(t *testing.T) {
	fts, vec := legs()
	if got := order(t, (&Index{fullTextWeight: 0.3, vectorWeight: 0.7}).fuse(fts, vec)); got[0] != "doc://b" {
		t.Errorf("vector-heavy fusion = %v, want the vector leg's first (b) on top", got)
	}
	if got := order(t, (&Index{fullTextWeight: 0.7, vectorWeight: 0.3}).fuse(fts, vec)); got[0] != "doc://a" {
		t.Errorf("full-text-heavy fusion = %v, want the full-text leg's first (a) on top", got)
	}
}

// Without a vector leg, a zero full-text weight must not flatten the scores:
// the full-text order is all there is.
func TestFuseFullTextAloneKeepsItsOrder(t *testing.T) {
	fts, _ := legs()
	got := order(t, (&Index{fullTextWeight: 0, vectorWeight: 1}).fuse(fts, nil))
	if want := []string{"doc://a", "doc://c", "doc://b"}; !slices.Equal(got, want) {
		t.Errorf("full-text alone = %v, want %v", got, want)
	}
}

package postgres

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/genai/llm"
)

// axisEmbedder puts the query and the texts holding "proche" on one axis, those
// holding "milieu" halfway, and the others near a second axis. It counts its
// calls.
type axisEmbedder struct {
	llm.Client
	calls int
}

func (e *axisEmbedder) Embeddings(_ context.Context, inputs []string, _ ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	e.calls++
	var vecs [][]float64
	for _, s := range inputs {
		v := make([]float64, DefaultVectorSize)
		switch {
		case strings.Contains(s, "proche") || strings.TrimSpace(s) == "zebra giraffe":
			v[0] = 1
		case strings.Contains(s, "milieu"):
			v[0], v[1] = 1, 1
		default:
			v[0], v[1] = 0.05, 1
		}
		vecs = append(vecs, v)
	}
	return stubEmbeddings{vecs: vecs}, nil
}

// TestLegWeightsLive checks the weights end to end on a real server: the order
// follows the weighted fusion, and a zero-weight leg is not run.
func TestLegWeightsLive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping: requires docker + postgres")
	}
	if os.Getenv("AMOXTLI_TEST_POSTGRES") == "" {
		t.Skip("set AMOXTLI_TEST_POSTGRES=1 to run (requires docker + postgres)")
	}
	ctx := context.Background()
	pool, err := resetDatabase(t, ctx, startPostgresContainer(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	emb := &axisEmbedder{}
	base := NewIndex(pool, emb, WithEmbeddingsModel("stub"))
	for name, text := range map[string]string{
		"lex": "# Lex\n\nzebra giraffe zebra giraffe zebra giraffe\n",
		"mid": "# Mid\n\nmilieu zebra giraffe\n",
		"vec": "# Vec\n\nproche sans aucun mot commun\n",
	} {
		d, err := markdown.Parse([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse("mem://" + name)
		if err != nil {
			t.Fatal(err)
		}
		d.SetSource(u)
		if err := base.Index(ctx, d); err != nil {
			t.Fatalf("%+v", err)
		}
	}
	for _, bm25 := range []bool{false, true} {
		for _, w := range []struct {
			ft, vec float64
			first   string
			embeds  int
		}{
			// lex is 1st and 3rd: 1/61+1/63 beats mid, 2nd in both: 2/62.
			{1, 1, "lex", 1}, {0.5, 0.5, "lex", 1},
			// 0.1/61+0.9/63 falls behind 1/62.
			{0.1, 0.9, "mid", 1},
			{0, 1, "vec", 1}, {1, 0, "lex", 0},
		} {
			i := NewIndex(pool, emb, WithEmbeddingsModel("stub"), WithBM25(bm25), WithLegWeights(w.ft, w.vec))
			emb.calls = 0
			res, err := i.Search(ctx, "zebra giraffe", index.SearchOptions{MaxResults: 10})
			if err != nil {
				t.Fatalf("%+v", err)
			}
			var got []string
			for _, r := range res {
				got = append(got, r.Source.Host)
			}
			t.Logf("bm25=%v %v/%v -> %v, embeddings calls %d", bm25, w.ft, w.vec, got, emb.calls)
			if len(got) == 0 || got[0] != w.first {
				t.Errorf("bm25=%v %v/%v: %v, want %s first", bm25, w.ft, w.vec, got, w.first)
			}
			if emb.calls != w.embeds {
				t.Errorf("%d embeddings calls, want %d", emb.calls, w.embeds)
			}
		}
	}
}

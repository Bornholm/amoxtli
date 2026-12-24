// Package postgres provides a hybrid index backed by PostgreSQL, combining
// native full-text search (tsvector + ts_rank) with vector similarity search
// (pgvector, cosine distance). Results from both legs are fused with
// Reciprocal Rank Fusion, each leg weighted (see WithLegWeights).
//
// The vector leg is only active when an llm.Client is provided; without one
// the index degrades gracefully to full-text search only. In both cases the
// target database must have the `vector` and `unaccent` extensions available
// (creating them requires sufficient privileges, e.g. the pgvector/pgvector
// Docker images).
package postgres

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/internal/cdc"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/genai/llm"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"
)

type Index struct {
	getPool       func(ctx context.Context) (*pgxpool.Pool, error)
	llm           llm.Client
	model         string
	maxWords      int
	vectorSize    int
	defaultConfig string
	// rankNormalization is the ts_rank normalization bit mask, and simpleUnion
	// whether the tsvector unions the language config with 'simple'. Both are
	// ranking knobs; simpleUnion additionally decides what gets stored, so it
	// must not be changed without a reindex.
	rankNormalization int
	simpleUnion       bool
	efSearchFactor    int
	// bm25 scores the full-text leg with BM25 instead of ts_rank (see
	// bm25.go); bm25RefreshMu and bm25Refreshing let one recomputation of its
	// statistics run at a time.
	bm25           bool
	bm25RefreshMu  sync.Mutex
	bm25Refreshing atomic.Bool
	// fullTextWeight and vectorWeight scale each leg's contribution to the
	// fusion; a zero weight skips the leg (see WithLegWeights).
	fullTextWeight float64
	vectorWeight   float64
}

const (
	// DefaultEFSearchFactor multiplies the requested limit to size the HNSW
	// result heap. Scanning more candidates than are returned is what lets the
	// graph traversal recover the neighbours it pruned early; 2 is the usual
	// starting point in pgvector's own tuning guidance.
	DefaultEFSearchFactor = 2

	// minEFSearch is pgvector's own default: never scan less than the server
	// would have on its own.
	minEFSearch = 40

	// maxEFSearch is pgvector's hard ceiling for hnsw.ef_search.
	maxEFSearch = 1000
)

type Options struct {
	// EmbeddingsModel identifies the embeddings model; snapshots generated
	// with a different model are rejected on restore.
	EmbeddingsModel string
	// VectorSize is the dimension of the pgvector column. Larger embeddings
	// are truncated then re-normalized (matryoshka-style).
	VectorSize int
	// MaxWords bounds the size of the chunks sent to the embeddings model.
	MaxWords int
	// TextSearchConfig is the regconfig used when language detection is
	// inconclusive (default "simple").
	TextSearchConfig string
	// EFSearchFactor multiplies a query's limit to size the HNSW result heap
	// (hnsw.ef_search). Raising it trades vector search latency for recall;
	// lowering it to 1 keeps the heap at the strict minimum. Defaults to
	// DefaultEFSearchFactor.
	EFSearchFactor int
	// RankNormalization is the third argument of ts_rank, a bit mask deciding
	// how the score accounts for document length. PostgreSQL's default of 0
	// means *no* length normalization at all: a long chunk accumulates matches
	// and outranks a short, precise one, where BM25 would have divided by
	// length. See RankNormalization* for the flags.
	RankNormalization int
	// SimpleConfigUnion keeps the historical tsvector construction, which
	// unions the detected language's tsvector with the 'simple' one, both when
	// indexing and when querying:
	//
	//	to_tsvector('english', …) || to_tsvector('simple', …)
	//
	// It buys recall — an unstemmed query term still matches — at a ranking
	// cost that is easy to miss: a word whose stem equals its surface form
	// contributes one lexeme, a word with irregular morphology contributes two,
	// so ts_rank silently weighs irregular words double. Defaults to true, the
	// behaviour every existing index was built with.
	SimpleConfigUnion bool
	// BM25 scores the full-text leg with BM25, from lexeme statistics kept in
	// the database, instead of ts_rank. See bm25.go.
	BM25 bool
	// FullTextWeight and VectorWeight scale each leg's contribution to the
	// Reciprocal Rank Fusion: a chunk ranked r by a leg receives
	// weight / (60 + r). Both default to 1, the unweighted fusion every index
	// ran before. Only their ratio changes the order; a zero weight skips the
	// leg entirely. See WithLegWeights.
	FullTextWeight float64
	VectorWeight   float64
}

// ts_rank normalization flags, as documented by PostgreSQL. They are a bit
// mask: combine with |.
const (
	// RankNormalizationNone is PostgreSQL's default: the score ignores document
	// length entirely.
	RankNormalizationNone = 0
	// RankNormalizationLogLength divides the rank by 1 + the logarithm of the
	// document length. The gentlest length correction, and the closest in
	// spirit to BM25's b parameter.
	RankNormalizationLogLength = 1
	// RankNormalizationLength divides the rank by the document length.
	RankNormalizationLength = 2
	// RankNormalizationUniqueWords divides the rank by the number of unique
	// words in the document.
	RankNormalizationUniqueWords = 8
	// RankNormalizationScale maps the rank into [0,1) as rank/(rank+1). It does
	// not correct for length on its own, but makes scores comparable.
	RankNormalizationScale = 32
)

type OptionFunc func(opts *Options)

func WithEmbeddingsModel(model string) OptionFunc {
	return func(opts *Options) {
		opts.EmbeddingsModel = model
	}
}

func WithVectorSize(size int) OptionFunc {
	return func(opts *Options) {
		opts.VectorSize = size
	}
}

func WithMaxWords(maxWords int) OptionFunc {
	return func(opts *Options) {
		opts.MaxWords = maxWords
	}
}

func WithTextSearchConfig(config string) OptionFunc {
	return func(opts *Options) {
		opts.TextSearchConfig = config
	}
}

// WithEFSearchFactor sets the multiplier applied to a query's limit to size the
// HNSW result heap (see Options.EFSearchFactor). A value below 1 is ignored.
func WithEFSearchFactor(factor int) OptionFunc {
	return func(opts *Options) {
		if factor >= 1 {
			opts.EFSearchFactor = factor
		}
	}
}

// WithRankNormalization sets the ts_rank normalization bit mask (see
// Options.RankNormalization). Negative values are ignored.
func WithRankNormalization(flags int) OptionFunc {
	return func(opts *Options) {
		if flags >= 0 {
			opts.RankNormalization = flags
		}
	}
}

// WithSimpleConfigUnion controls whether the tsvector unions the detected
// language's lexemes with the 'simple' ones (see Options.SimpleConfigUnion).
//
// It must match between indexing and querying: turning it off only at query
// time searches for stemmed lexemes in an index that also stores unstemmed
// ones, which changes the ranking without changing what was stored. Switching
// it therefore requires a reindex.
func WithSimpleConfigUnion(union bool) OptionFunc {
	return func(opts *Options) {
		opts.SimpleConfigUnion = union
	}
}

// WithBM25 scores the full-text leg with BM25 instead of ts_rank (see
// Options.BM25).
func WithBM25(enabled bool) OptionFunc {
	return func(opts *Options) {
		opts.BM25 = enabled
	}
}

// WithLegWeights sets the weights of the full-text and vector legs in the
// fusion (see Options.FullTextWeight). Equal weights leave the order of the
// unweighted fusion unchanged.
//
// An equal fusion lets the weaker leg pull down chunks the stronger one ranks
// first. On corpora where the dense leg is the stronger, a weighting around
// 0.3 / 0.7 recovers most of that loss; the right ratio depends on the corpus
// and the embeddings model, so measure it on questions with known answers.
//
// A zero weight skips the leg, which saves its query (and, for the vector leg,
// the embeddings call). A negative or non-finite weight, or two zero weights,
// is ignored.
func WithLegWeights(fullText, vector float64) OptionFunc {
	return func(opts *Options) {
		if !validWeight(fullText) || !validWeight(vector) || (fullText == 0 && vector == 0) {
			return
		}
		opts.FullTextWeight = fullText
		opts.VectorWeight = vector
	}
}

// validWeight reports whether w is a finite, non-negative number. NaN fails
// the comparison.
func validWeight(w float64) bool {
	return w >= 0 && !math.IsInf(w, 1)
}

func NewOptions(funcs ...OptionFunc) *Options {
	opts := &Options{
		VectorSize:        DefaultVectorSize,
		MaxWords:          2000,
		TextSearchConfig:  "simple",
		EFSearchFactor:    DefaultEFSearchFactor,
		RankNormalization: RankNormalizationNone,
		SimpleConfigUnion: true,
		FullTextWeight:    1,
		VectorWeight:      1,
	}
	for _, fn := range funcs {
		fn(opts)
	}
	return opts
}

// NewIndex creates a hybrid PostgreSQL index on top of the given pool. The
// pool remains owned by the caller. A nil llm.Client disables the vector leg
// (full-text search only).
func NewIndex(pool *pgxpool.Pool, client llm.Client, funcs ...OptionFunc) *Index {
	opts := NewOptions(funcs...)
	return &Index{
		getPool:           createGetPool(pool, append(migrations(opts.VectorSize), bm25Migrations()...)),
		bm25:              opts.BM25,
		llm:               client,
		model:             opts.EmbeddingsModel,
		maxWords:          opts.MaxWords,
		vectorSize:        opts.VectorSize,
		defaultConfig:     opts.TextSearchConfig,
		efSearchFactor:    opts.EFSearchFactor,
		rankNormalization: opts.RankNormalization,
		simpleUnion:       opts.SimpleConfigUnion,
		fullTextWeight:    opts.FullTextWeight,
		vectorWeight:      opts.VectorWeight,
	}
}

var _ index.Index = &Index{}

type indexableChunk struct {
	Section  model.Section
	Text     string
	ChunkIdx int
}

func estimateTokens(text string) int {
	return len(text) / charsPerToken
}

const (
	charsPerToken = 4

	maxBatchItemCount = 100

	targetBatchTokens = 6000

	// overlapChars is the overlap of the windows cutting a single line
	// longer than a chunk.
	overlapChars = 200
)

// Index implements index.Index.
func (i *Index) Index(ctx context.Context, document model.Document, funcs ...index.OptionFunc) error {
	opts := index.NewOptions(funcs...)

	source := document.Source()
	if source == nil {
		return errors.New("source missing")
	}

	chunksToProcess, err := collectChunks(document, i.maxWords*6)
	if err != nil {
		return errors.WithStack(err)
	}

	defer func() {
		if opts.OnProgress != nil {
			opts.OnProgress(1.0)
		}
	}()

	pool, err := i.getPool(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return errors.WithStack(err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `DELETE FROM amoxtli_chunks WHERE source = $1`, source.String())
	if err != nil {
		return errors.WithStack(err)
	}
	changed := tag.RowsAffected() + int64(len(chunksToProcess))

	// Refresh this index's copy of the document metadata in the same
	// transaction as its chunks, so the two can never disagree. The delete
	// covers the case of a document re-indexed without metadata.
	if _, err := tx.Exec(ctx, `DELETE FROM amoxtli_document_metadata WHERE source = $1`, source.String()); err != nil {
		return errors.WithStack(err)
	}
	if err := writeDocumentMetadata(ctx, tx, source.String(), model.Metadata(document)); err != nil {
		return errors.WithStack(err)
	}

	totalIndexed := 0
	onChunkIndexed := func() {
		if opts.OnProgress == nil {
			return
		}

		totalIndexed++
		opts.OnProgress(float32(totalIndexed) / float32(len(chunksToProcess)))
	}

	var batchItems []*indexableChunk
	var batchTexts []string
	currentBatchTokens := 0

	flushBatch := func() error {
		if len(batchItems) == 0 {
			return nil
		}

		var embeddings [][]float64
		if i.llm != nil {
			res, err := i.llm.Embeddings(ctx, batchTexts)
			if err != nil {
				return errors.Wrap(err, "generation failed")
			}

			embeddings = res.Embeddings()

			if len(embeddings) != len(batchItems) {
				return errors.New("vector count mismatch")
			}
		}

		for idx, item := range batchItems {
			var embedding any
			if embeddings != nil {
				vec, err := normalizeVector(embeddings[idx], i.vectorSize)
				if err != nil {
					return errors.WithStack(err)
				}
				embedding = vectorLiteral(vec)
			}

			if err := i.insertChunk(ctx, tx, item, embedding); err != nil {
				return errors.WithStack(err)
			}

			onChunkIndexed()
		}

		return nil
	}

	for _, chunk := range chunksToProcess {
		tokenEst := estimateTokens(chunk.Text)

		isBatchFull := (len(batchItems) >= maxBatchItemCount) ||
			(currentBatchTokens+tokenEst >= targetBatchTokens)

		if isBatchFull {
			if err := flushBatch(); err != nil {
				return errors.WithStack(err)
			}
			batchItems = nil
			batchTexts = nil
			currentBatchTokens = 0
		}

		batchItems = append(batchItems, chunk)
		batchTexts = append(batchTexts, chunk.Text)
		currentBatchTokens += tokenEst
	}

	if err := flushBatch(); err != nil {
		return errors.WithStack(err)
	}

	// Last, so that the counter's row stays locked as briefly as possible.
	if err := noteChunksChanged(ctx, tx, changed); err != nil {
		return errors.WithStack(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

func (i *Index) insertChunk(ctx context.Context, tx pgx.Tx, item *indexableChunk, embedding any) error {
	lang := detectTextSearchConfig(item.Text, i.defaultConfig)

	var chunkID int64
	err := tx.QueryRow(ctx, `
		INSERT INTO amoxtli_chunks (source, section_id, chunk_index, content, lang, tsv, embedding)
		VALUES ($1, $2, $3, $4, $5,
			`+i.tsvectorExpr("$5::text::regconfig", "$4")+`,
			$6::vector)
		RETURNING id;
	`,
		item.Section.Document().Source().String(),
		string(item.Section.ID()),
		item.ChunkIdx,
		item.Text,
		lang,
		embedding,
	).Scan(&chunkID)
	if err != nil {
		return errors.WithStack(err)
	}

	for _, coll := range item.Section.Document().Collections() {
		_, err := tx.Exec(ctx, `
			INSERT INTO amoxtli_chunk_collections (chunk_id, collection_id)
			VALUES ($1, $2)
			ON CONFLICT DO NOTHING;
		`, chunkID, string(coll.ID()))
		if err != nil {
			return errors.WithStack(err)
		}
	}

	return nil
}

func collectChunks(document model.Document, limitChars int) ([]*indexableChunk, error) {
	var chunksToProcess []*indexableChunk

	var collect func(s model.Section) error
	collect = func(s model.Section) error {
		content, err := s.Content()
		if err != nil {
			return errors.WithStack(err)
		}
		// Trimmed like the sqlite-vec index, so that a fresh parse and the store
		// round-trip give the same chunks. Oversized sections are cut at
		// content-defined paragraph boundaries: an edit then only changes the
		// chunks around it, and the others keep their embeddings cache key.
		textStr := strings.TrimSpace(string(content))

		// A blank section gives no chunk: cdc.Split drops the blank pieces.
		for idx, chunkText := range cdc.Split(textStr, limitChars, overlapChars) {
			chunksToProcess = append(chunksToProcess, &indexableChunk{
				Section:  s,
				Text:     chunkText,
				ChunkIdx: idx,
			})
		}

		for _, child := range s.Sections() {
			if err := collect(child); err != nil {
				return errors.WithStack(err)
			}
		}
		return nil
	}

	for _, s := range document.Sections() {
		if err := collect(s); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	return chunksToProcess, nil
}

// DeleteBySource implements index.Index.
func (i *Index) DeleteBySource(ctx context.Context, source *url.URL) error {
	pool, err := i.getPool(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	tag, err := pool.Exec(ctx, `DELETE FROM amoxtli_chunks WHERE source = $1`, source.String())
	if err != nil {
		return errors.WithStack(err)
	}
	if err := noteChunksChanged(ctx, pool, tag.RowsAffected()); err != nil {
		return errors.WithStack(err)
	}

	// A stale metadata row would let a filter match a document this index no
	// longer holds.
	if _, err := pool.Exec(ctx, `DELETE FROM amoxtli_document_metadata WHERE source = $1`, source.String()); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// DeleteByID implements index.Index.
func (i *Index) DeleteByID(ctx context.Context, ids ...model.SectionID) error {
	pool, err := i.getPool(ctx)
	if err != nil {
		return errors.WithStack(err)
	}

	rawIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		rawIDs = append(rawIDs, string(id))
	}

	tag, err := pool.Exec(ctx, `DELETE FROM amoxtli_chunks WHERE section_id = ANY($1)`, rawIDs)
	if err != nil {
		return errors.WithStack(err)
	}
	if err := noteChunksChanged(ctx, pool, tag.RowsAffected()); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

type chunkHit struct {
	ID        int64
	Source    string
	SectionID string
}

// rrfK is the standard Reciprocal Rank Fusion smoothing constant.
const rrfK = 60

// Search implements index.Index.
func (i *Index) Search(ctx context.Context, query string, opts index.SearchOptions) ([]*index.SearchResult, error) {
	return i.search(ctx, query, nil, opts)
}

// SearchFiltered implements index.FilterableIndex: the metadata filter is
// applied inside both legs, before their fusion. Filtering after the fusion
// would let a selective filter empty a leg's top-k — the very problem the
// capability exists to solve — so each leg returns its own k matching rows.
//
// The translation is validated against the shared conformance suite
// (index/filtertest), which is what allows this index to advertise the
// capability.
func (i *Index) SearchFiltered(ctx context.Context, query string, filter index.Filter, opts index.SearchOptions) ([]*index.SearchResult, error) {
	return i.search(ctx, query, filter, opts)
}

func (i *Index) search(ctx context.Context, query string, filter index.Filter, opts index.SearchOptions) ([]*index.SearchResult, error) {
	// Reject invalid keys before any SQL is built.
	if err := filter.Validate(); err != nil {
		return nil, errors.WithStack(err)
	}

	pool, err := i.getPool(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	limit := opts.MaxResults
	if limit <= 0 {
		limit = 10
	}

	// The two legs are independent, and the vector one opens with a remote
	// embeddings call: run sequentially, the full-text leg would sit idle for the
	// whole round-trip. Concurrently, a hybrid search costs the slower of the two
	// legs instead of their sum. pgxpool is safe for concurrent use, and the
	// errgroup context cancels the surviving leg as soon as the other fails.
	var (
		ftsHits []chunkHit
		vecHits []chunkHit
	)

	group, groupCtx := errgroup.WithContext(ctx)

	fullTextOn, vectorOn := i.activeLegs()
	if fullTextOn {
		group.Go(func() error {
			var err error
			ftsHits, err = i.ftsSearch(groupCtx, pool, query, filter, opts, limit)
			return errors.WithStack(err)
		})
	}

	if vectorOn {
		group.Go(func() error {
			var err error
			vecHits, err = i.vecSearch(groupCtx, pool, query, filter, opts, limit)
			return errors.WithStack(err)
		})
	}

	if err := group.Wait(); err != nil {
		return nil, errors.WithStack(err)
	}

	return index.AggregateHits(i.fuse(ftsHits, vecHits), limit)
}

// activeLegs reports which legs a search runs. A zero-weight leg would add
// nothing to the fused scores: it is not run. Without a vector leg the
// full-text one always runs, whatever its weight, so that the index never
// returns nothing by configuration.
func (i *Index) activeLegs() (fullText, vector bool) {
	vector = i.llm != nil && i.vectorWeight > 0
	return i.fullTextWeight > 0 || !vector, vector
}

// fuse merges the two legs' ranked chunks with weighted Reciprocal Rank
// Fusion. A full-text leg run without a vector leg keeps a positive weight,
// so that its order survives a zero full-text weight.
func (i *Index) fuse(ftsHits, vecHits []chunkHit) []index.Hit {
	ftsWeight := i.fullTextWeight
	if ftsWeight <= 0 {
		ftsWeight = 1
	}

	fusedScores := map[int64]float64{}
	hitsByID := map[int64]chunkHit{}

	for rank, hit := range ftsHits {
		fusedScores[hit.ID] += ftsWeight / float64(rrfK+rank+1)
		hitsByID[hit.ID] = hit
	}
	for rank, hit := range vecHits {
		fusedScores[hit.ID] += i.vectorWeight / float64(rrfK+rank+1)
		hitsByID[hit.ID] = hit
	}

	hits := make([]index.Hit, 0, len(hitsByID))
	for id, hit := range hitsByID {
		hits = append(hits, index.Hit{Source: hit.Source, Section: model.SectionID(hit.SectionID), Score: fusedScores[id]})
	}
	return hits
}

// tsvectorExpr builds the SQL producing a chunk's (or a query's) tsvector.
// Indexing and querying must use the same expression, or the query would look
// for lexemes the index never stored.
func (i *Index) tsvectorExpr(configExpr, textExpr string) string {
	lang := "to_tsvector(" + configExpr + ", unaccent(" + textExpr + "))"
	if !i.simpleUnion {
		return lang
	}

	return lang + " || to_tsvector('simple', unaccent(" + textExpr + "))"
}

// queryLexemesExpr builds the SQL producing the lexemes a query searches for,
// as a text array: the language's, and with the 'simple' union the unstemmed
// words too, except the language's stop words. ts_rank has no IDF, and BM25's
// is not negligible on a small table: a stop word kept from the 'simple'
// config made either rank a section on its articles and pronouns.
func (i *Index) queryLexemesExpr(configExpr, textExpr string) string {
	lang := "tsvector_to_array(to_tsvector(" + configExpr + ", unaccent(" + textExpr + ")))"
	if !i.simpleUnion {
		return lang
	}

	return `(SELECT array_agg(w) FROM (
			SELECT unnest(` + lang + `) AS w
			UNION
			SELECT w FROM unnest(tsvector_to_array(to_tsvector('simple', unaccent(` + textExpr + `)))) AS w
			WHERE to_tsvector(` + configExpr + `, w) <> ''::tsvector
		) words)`
}

// rankExpr builds the ts_rank call ordering the full-text leg. The
// normalization argument is omitted when zero so that an index configured with
// the defaults emits exactly the SQL it always did.
func (i *Index) rankExpr(tsvExpr, queryExpr string) string {
	if i.rankNormalization == RankNormalizationNone {
		return "ts_rank(" + tsvExpr + ", " + queryExpr + ")"
	}

	return fmt.Sprintf("ts_rank(%s, %s, %d)", tsvExpr, queryExpr, i.rankNormalization)
}

// ftsSearch runs the full-text leg. The query is normalized (unaccent +
// stemming for the detected language and the 'simple' config) then rewritten
// as a disjunction of lexemes, mirroring the OR semantics of a bleve match
// query; ts_rank orders the hits.
func (i *Index) ftsSearch(ctx context.Context, pool *pgxpool.Pool, query string, filter index.Filter, opts index.SearchOptions, limit int) ([]chunkHit, error) {
	if i.bm25 {
		return i.ftsSearchBM25(ctx, pool, query, filter, opts, limit)
	}
	config := detectTextSearchConfig(query, i.defaultConfig)

	a := &args{}
	configParam := a.bind(config)
	queryParam := a.bind(query)

	sql := `
		WITH q AS (
			SELECT to_tsquery('simple', string_agg(quoted, ' | ')) AS query
			FROM (
				SELECT '''' || replace(lexeme, '''', '''''') || '''' AS quoted
				FROM unnest(` + i.queryLexemesExpr(configParam+"::regconfig", queryParam) + `) AS lexeme
			) lexemes
		)
		SELECT c.id, c.source, c.section_id
		FROM amoxtli_chunks c
		CROSS JOIN q`

	if len(filter) > 0 {
		sql += metadataJoin
	}

	sql += ` WHERE q.query IS NOT NULL AND c.tsv @@ q.query`

	if len(opts.Collections) > 0 {
		sql += ` AND EXISTS (
			SELECT 1 FROM amoxtli_chunk_collections cc
			WHERE cc.chunk_id = c.id AND cc.collection_id = ANY(` + a.bind(collectionIDs(opts.Collections)) + `)
		)`
	}

	// The filter restricts the rows *before* LIMIT, so the leg returns its own
	// top-k among matching documents rather than a top-k the filter may empty.
	if len(filter) > 0 {
		clause, err := buildFilterSQL(filter, a)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		sql += ` AND (` + clause + `)`
	}

	sql += fmt.Sprintf(` ORDER BY %s DESC LIMIT %d`, i.rankExpr("c.tsv", "q.query"), limit)

	return queryChunkHits(ctx, pool, sql, a.values...)
}

// vecSearch runs the vector leg (cosine KNN over the pgvector column).
func (i *Index) vecSearch(ctx context.Context, pool *pgxpool.Pool, query string, filter index.Filter, opts index.SearchOptions, limit int) ([]chunkHit, error) {
	res, err := i.llm.Embeddings(ctx, []string{query})
	if err != nil {
		return nil, errors.WithStack(err)
	}

	vec, err := normalizeVector(res.Embeddings()[0], i.vectorSize)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	a := &args{}
	vecParam := a.bind(vectorLiteral(vec))

	sql := `
		SELECT c.id, c.source, c.section_id
		FROM amoxtli_chunks c`

	if len(filter) > 0 {
		sql += metadataJoin
	}

	sql += ` WHERE c.embedding IS NOT NULL`

	if len(opts.Collections) > 0 {
		sql += ` AND EXISTS (
			SELECT 1 FROM amoxtli_chunk_collections cc
			WHERE cc.chunk_id = c.id AND cc.collection_id = ANY(` + a.bind(collectionIDs(opts.Collections)) + `)
		)`
	}

	// Same reasoning as the full-text leg: filtering before LIMIT keeps the
	// KNN's k slots for matching documents.
	if len(filter) > 0 {
		clause, err := buildFilterSQL(filter, a)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		sql += ` AND (` + clause + `)`
	}

	sql += fmt.Sprintf(` ORDER BY c.embedding <=> %s::vector LIMIT %d`, vecParam, limit)

	return i.queryANN(ctx, pool, limit, sql, a.values...)
}

// queryANN runs the KNN query with hnsw.ef_search raised to cover the requested
// limit.
//
// pgvector's default ef_search is 40: the HNSW scan keeps only 40 candidates in
// its result heap, so a query asking for more than that silently comes back
// short — and, well before that point, degraded. The candidate windows the
// search pipeline uses go up to 500, so the default would quietly cap the recall
// of the vector leg on exactly the searches that over-fetch the most (reranking,
// deep pagination, selective metadata filters).
//
// The setting is transaction-scoped (SET LOCAL) so it cannot leak to the next
// user of a pooled connection. A backend whose pgvector is too old to know the
// GUC falls back to a plain query rather than failing the search.
func (i *Index) queryANN(ctx context.Context, pool *pgxpool.Pool, limit int, sql string, args ...any) ([]chunkHit, error) {
	efSearch := i.efSearch(limit)

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer tx.Rollback(ctx)

	// SET LOCAL takes no bind parameters; efSearch is an int this package
	// computed and bounded, never caller-supplied text.
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL hnsw.ef_search = %d`, efSearch)); err != nil {
		slog.WarnContext(ctx, "postgres: could not raise hnsw.ef_search, vector recall may be capped by the server default",
			slog.Int("efSearch", efSearch),
			slog.Any("error", errors.WithStack(err)),
		)

		// The failed statement aborted the transaction; the query has to be
		// replayed on a clean connection.
		return queryChunkHits(ctx, pool, sql, args...)
	}

	hits, err := queryChunkHits(ctx, tx, sql, args...)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return hits, nil
}

// efSearch sizes the HNSW result heap for a query returning limit rows. It never
// goes below the requested limit — a heap smaller than the limit cannot fill it
// — and applies the configured over-scan factor on top, since candidates are
// pruned along the way.
func (i *Index) efSearch(limit int) int {
	ef := max(limit*i.efSearchFactor, minEFSearch)

	return min(ef, maxEFSearch)
}

// querier is the subset of pgxpool.Pool / pgx.Tx the read path needs, so the
// vector leg can run its query inside the transaction carrying its SET LOCAL.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func queryChunkHits(ctx context.Context, q querier, sql string, args ...any) ([]chunkHit, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer rows.Close()

	var hits []chunkHit
	for rows.Next() {
		var hit chunkHit
		if err := rows.Scan(&hit.ID, &hit.Source, &hit.SectionID); err != nil {
			return nil, errors.WithStack(err)
		}
		hits = append(hits, hit)
	}

	if err := rows.Err(); err != nil {
		return nil, errors.WithStack(err)
	}

	return hits, nil
}

func collectionIDs(ids []model.CollectionID) []string {
	raw := make([]string, 0, len(ids))
	for _, id := range ids {
		raw = append(raw, string(id))
	}
	return raw
}

// normalizeVector truncates the embedding to size dimensions then
// re-normalizes it (L2), so that models emitting larger vectors than the
// column dimension remain usable (matryoshka-style truncation).
func normalizeVector(embedding []float64, size int) ([]float32, error) {
	if len(embedding) < size {
		return nil, errors.Errorf("embedding has %d dimensions, expected at least %d", len(embedding), size)
	}

	truncated := embedding[:size]

	var norm float64
	for _, v := range truncated {
		norm += v * v
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		norm = 1
	}

	vec := make([]float32, size)
	for idx, v := range truncated {
		vec[idx] = float32(v / norm)
	}

	return vec, nil
}

func vectorLiteral(vec []float32) string {
	var sb strings.Builder
	sb.WriteByte('[')
	for idx, v := range vec {
		if idx > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatFloat(float64(v), 'f', -1, 32))
	}
	sb.WriteByte(']')
	return sb.String()
}

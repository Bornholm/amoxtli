package amoxtli

import (
	"context"
	"net/url"
	"time"

	"github.com/bornholm/amoxtli/blob"
	"github.com/bornholm/amoxtli/convert"
	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/internal/stagectx"
	"github.com/bornholm/amoxtli/markdown/imagetext"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/retrieval"
	"github.com/bornholm/amoxtli/sourcecode"
	"github.com/bornholm/amoxtli/task"
	"github.com/bornholm/genai/llm"
)

// Indexer identifies a weighted index.Index inside the search pipeline.
type Indexer struct {
	// ID identifies the indexer in the pipeline (e.g. "bleve", "postgres").
	ID string
	// Index is any implementation of the index.Index contract.
	Index index.Index
	// Weight is the relative weight of this indexer when merging scores.
	Weight float64
}

// Stage identifies an LLM-driven retrieval stage that can be given a dedicated
// client with WithStageLLMClient.
type Stage string

const (
	// StageHyDE is the hypothetical-answer query expansion (semantic indexes).
	StageHyDE Stage = "hyde"
	// StageJudge is the relevance judge filtering retrieved sections.
	StageJudge Stage = "judge"
	// StageGrounding is the fused evidence evaluator (relevance + verdict).
	StageGrounding Stage = "grounding"
	// StageRerank is the LLM reranker reordering fused results.
	StageRerank Stage = "rerank"
	// StageDecompose splits a complex question into sub-questions.
	StageDecompose Stage = "decompose"
	// StageReformulate rewrites the query for iterative re-retrieval.
	StageReformulate Stage = "reformulate"
	// StageTranslate translates the query into the corpus languages (lexical
	// indexes).
	StageTranslate Stage = "translate"
	// StageAnswer writes an answer citing the retrieved sections (see
	// Codex.Answer).
	StageAnswer Stage = "answer"
)

// Stages lists every stage accepted by WithStageLLMClient.
var Stages = []Stage{StageHyDE, StageJudge, StageGrounding, StageRerank, StageDecompose, StageReformulate, StageTranslate, StageAnswer}

type options struct {
	llmClient          llm.Client
	stageClients       map[Stage]llm.Client
	fileConverter      convert.Converter
	sourceCode         *sourcecode.Registry
	imageEnrichment    bool
	imageEnrichOptions []imagetext.OptionFunc
	blobs              blob.Store
	maxWordsPerSection int
	maxTotalWords      int
	maxSectionWords    int
	taskParallelism    int
	disableHyDE        bool
	disableJudge       bool
	// Query translation widens the lexical query with the corpus languages.
	queryTranslation    bool
	translationMaxLangs int
	snapshotBoundary    string
	// Grounding & explicit re-retrieval (see CheckGrounding / SearchIterative).
	groundingCheck             bool
	groundingFailOpen          bool
	groundingMinScore          float64
	groundingMode              retrieval.GroundingMode
	iterativeRetrieval         bool
	iterativeMaxRounds         int
	queryDecomposition         bool
	decompositionMaxSubQueries int
	// Reranking reorders fused results with an LLM before pagination.
	reranking bool
	// rerankWindow is the number of first fused candidates the reranker
	// orders; 0 keeps the manager's window, relative to the page size.
	rerankWindow int
	// lexicalReranking reorders fused results with the model-free lexical
	// reranker. Mutually exclusive with reranking: the manager holds a single
	// reranker slot.
	lexicalReranking bool
	// relevanceModel, when set, replaces the LLM in the reranker and the
	// evidence evaluator.
	relevanceModel retrieval.RelevanceModel
	// relevanceWeight is the share of the relevance model in the reranking
	// score.
	relevanceWeight float64
	// relevanceThreshold is the probability above which the relevance model
	// keeps a section in the evidence evaluator; nil keeps the default.
	relevanceThreshold *float64
	// relevanceGrounding makes the relevance model judge the evidence even
	// when an LLM client serves the grounding stage.
	relevanceGrounding bool
	lexicalWeights     retrieval.LexicalWeights
	lexicalTokenizer   retrieval.Tokenizer
	// Indexers composing the search pipeline.
	indexers []Indexer
	// Explicit components.
	index      index.Index
	store      ingest.Store
	taskRunner task.Runner
	// closeTimeout bounds how long Close waits for in-flight tasks to drain.
	closeTimeout time.Duration
	// persistentTasks enables a gorm-backed task runner sharing the store's
	// database; stagingDir is the stable staging directory tasks are resumed
	// from.
	persistentTasks bool
	stagingDir      string
	// observability wraps the LLM client with the OpenTelemetry decorator so its
	// calls emit spans and token/latency metrics.
	observability bool
	// ontology is the schema of the facts to extract, nil for none.
	ontology   *ontology.Schema
	extractors []ontology.Extractor
}

func defaultOptions() *options {
	return &options{
		maxWordsPerSection: 250,
		// 8000 words map to roughly 14k tokens at the ~1.8 tokens/word measured
		// on mixed French prose and source code, leaving comfortable headroom
		// below the common 32k-token context limit of chat endpoints once the
		// system prompt, JSON schema and completion are accounted for (the
		// previous 12000-word default flirted with 22k tokens). It also bounds
		// the cost of every LLM retrieval stage (judge, reranker, evidence
		// evaluator), which is billed per search.
		maxTotalWords:    8000,
		taskParallelism:  5,
		snapshotBoundary: "amoxtli-snapshot-v1",
		// Grounding defaults to demote, not filter: SciFact evaluations (300
		// queries, capable chat model) show demote preserves recall@k while
		// improving ranking (nDCG@10 / MRR) by re-ordering the relevant
		// evidence first, whereas filter trades most of the recall away for
		// list precision — useful only for short-list RAG. Override with
		// WithGroundingMode(GroundingFilter).
		groundingMode:              retrieval.GroundingDemote,
		groundingMinScore:          0.4,
		relevanceWeight:            retrieval.DefaultRerankWeight,
		iterativeMaxRounds:         1,
		decompositionMaxSubQueries: 3,
		closeTimeout:               30 * time.Second,
	}
}

// Option is a function that configures a Codex instance.
type Option func(*options)

// WithLLMClient sets the default LLM client used by every LLM retrieval stage
// (HyDE, Judge, grounding, reranker, decomposition, reformulation) unless a
// stage has its own client (WithStageLLMClient).
func WithLLMClient(client llm.Client) Option {
	return func(o *options) {
		o.llmClient = client
	}
}

// WithStageLLMClient assigns a dedicated LLM client to a single retrieval
// stage, overriding WithLLMClient for that stage. The main lever on the LLM
// cost of a search: point the cheap, high-volume stages (HyDE, Judge) at a
// small fast model while keeping a stronger model for the rest. It can be
// called once per stage; a nil client removes the override.
func WithStageLLMClient(stage Stage, client llm.Client) Option {
	return func(o *options) {
		if o.stageClients == nil {
			o.stageClients = map[Stage]llm.Client{}
		}
		if client == nil {
			delete(o.stageClients, stage)
			return
		}
		o.stageClients[stage] = client
	}
}

// clientFor resolves the client of a stage: its dedicated client when set,
// otherwise the default WithLLMClient one (possibly nil).
func (o *options) clientFor(stage Stage) llm.Client {
	if c, ok := o.stageClients[stage]; ok {
		return c
	}
	return o.llmClient
}

// WithObservability wraps the configured LLM client (WithLLMClient) with the
// OpenTelemetry decorator so the HyDE, Judge, grounding and reranker LLM calls
// emit spans and token/latency metrics under the amoxtli instrumentation scope.
// Search latency is instrumented unconditionally. It has no effect unless an
// LLM client is set. Embeddings issued by an index built by the caller
// (sqlitevec/postgres) are not covered here — wrap that client yourself with
// llmx.NewObservableClient if you want their metrics too.
func WithObservability() Option {
	return func(o *options) {
		o.observability = true
	}
}

// WithOntology extracts facts from the documents when they are indexed, for
// QueryFacts to answer from. The store must implement ontology.Store, as those
// of ingest/gorm do.
//
// Documents indexed before keep the facts they had, or none: call RebuildFacts
// after enabling an ontology or changing it.
func WithOntology(schema *ontology.Schema, extractors ...ontology.Extractor) Option {
	return func(o *options) {
		o.ontology = schema
		o.extractors = extractors
	}
}

// WithFileConverter sets a file converter for converting files before indexing.
func WithFileConverter(fc convert.Converter) Option {
	return func(o *options) {
		o.fileConverter = fc
	}
}

// WithSourceCode enables source-code indexing for the file extensions
// registered in the registry (see sourcecode.DefaultRegistry). Source files
// are parsed with tree-sitter into declaration-level sections and tagged with
// `type=code` and `language=<name>` metadata, filterable at search time with
// WithSearchFilter.
func WithSourceCode(registry *sourcecode.Registry) Option {
	return func(o *options) {
		o.sourceCode = registry
	}
}

// WithImageEnrichment describes the images embedded in indexed documents with
// a vision LLM and inserts the descriptions, as text, next to each image —
// making them findable through the same full-text and semantic search as the
// rest of the document. It applies to native markdown files as well as to the
// output of the file converters (pandoc, LibreOffice, GenAI OCR); source files
// are left alone.
//
// Without an explicit describer, one is built from the LLM client set by
// WithLLMClient, which must then support image attachments. With neither, a
// blob store (WithBlobStore) alone keeps the images displayable, stored and
// referenced but not described. Pass a dedicated
// vision model — and the description cache — with imagetext.WithDescriber:
//
//	amoxtli.WithImageEnrichment(
//	    imagetext.WithDescriber(vision.NewLLMDescriber(visionClient)),
//	    imagetext.WithMaxImagesPerDocument(16),
//	)
//
// Relative image paths are resolved against the directory of the indexed file
// (file: sources only) and strictly confined to it; remote images are never
// fetched unless imagetext.WithHTTPFetcher is given.
func WithImageEnrichment(funcs ...imagetext.OptionFunc) Option {
	return func(o *options) {
		o.imageEnrichment = true
		o.imageEnrichOptions = append(o.imageEnrichOptions, funcs...)
	}
}

// WithBlobStore makes indexed images displayable again, not merely searchable:
// each described image is stored, content-addressed, and referenced in the
// document by the internal URI `amoxtli://images/<hash>`. Unlike a data URI
// that destination survives the rendering of a chunk, so a consumer (typically
// an MCP agent) sees the reference next to the description and can fetch the
// bytes back.
//
// It also feeds the image enrichment (WithImageEnrichment) unless that one was
// given a store of its own, and lets the cleanup task collect the blobs no
// document references any more.
func WithBlobStore(store blob.Store) Option {
	return func(o *options) {
		o.blobs = store
	}
}

// WithIndexers declares the set of indexers composing the search pipeline,
// each with its relative weight. It can be called several times; indexers
// accumulate.
//
// Any implementation of index.Index can be plugged in; conformance can be
// verified with the index/testsuite package. Build the backends with their
// own constructors, e.g. bleve.OpenOrCreate(...), sqlitevec.NewIndex(...) or
// postgres.NewIndex(...), and wrap each in an Indexer.
func WithIndexers(indexers ...Indexer) Option {
	return func(o *options) {
		o.indexers = append(o.indexers, indexers...)
	}
}

// WithMaxWordsPerSection sets the maximum number of words per document section.
func WithMaxWordsPerSection(n int) Option {
	return func(o *options) {
		o.maxWordsPerSection = n
	}
}

// WithMaxTotalWords bounds the prompt size (in words) shared by the LLM
// retrieval stages: the Judge transformer, the LLM reranker and the grounding
// evidence evaluator. Words are only a coarse proxy for tokens, so keep it low
// enough that the resulting prompt fits the chat endpoint's context window.
func WithMaxTotalWords(n int) Option {
	return func(o *options) {
		o.maxTotalWords = n
	}
}

// WithMaxWordsPerSectionInPrompt bounds how many words of each retrieved
// section are included in the prompts of the LLM retrieval stages (Judge,
// reranker, evidence evaluator), on top of the total WithMaxTotalWords budget.
// Relevance can almost always be judged from the beginning of a section, so a
// low cap (default 200) cuts the per-search prompt cost with little quality
// impact. <= 0 keeps the default.
func WithMaxWordsPerSectionInPrompt(n int) Option {
	return func(o *options) {
		o.maxSectionWords = n
	}
}

// WithTaskParallelism sets the number of concurrent tasks allowed.
func WithTaskParallelism(n int) Option {
	return func(o *options) {
		o.taskParallelism = n
	}
}

// WithDisableHyDE disables the HyDE query transformer.
func WithDisableHyDE() Option {
	return func(o *options) {
		o.disableHyDE = true
	}
}

// WithQueryTranslation widens the query sent to lexical (full-text) indexes
// with its translation into the languages the corpus is written in, taken from
// the "lang" metadata detected at ingestion.
//
// It is opt-in, unlike HyDE: it costs one LLM call per search and only pays off
// when the corpus and the questions are not in the same language. Measured on
// SciFact, asking in French over an English corpus costs the lexical leg 40% of
// its nDCG@10 — but a monolingual corpus queried in its own language has
// nothing to gain (the transformer then skips the call entirely).
//
// The semantic leg is deliberately left untouched: a multilingual embedding
// model already crosses the language barrier on its own.
//
// maxLanguages bounds how many corpus languages the query is translated into,
// most represented first; 0 selects the default (2).
func WithQueryTranslation(maxLanguages int) Option {
	return func(o *options) {
		o.queryTranslation = true
		o.translationMaxLangs = maxLanguages
	}
}

// WithDisableJudge disables the Judge results transformer.
func WithDisableJudge() Option {
	return func(o *options) {
		o.disableJudge = true
	}
}

// WithGroundingCheck enables the fused evidence evaluator: a single LLM call
// that both relevance-filters the retrieved evidence and judges whether it
// supports a reliable answer (the grounding γ verdict). It makes CheckGrounding
// available as a standalone step and gates the re-retrieval loop of
// SearchIterative. When enabled it replaces the Judge results transformer in the
// pipeline (Search then relies on the evaluator for relevance filtering),
// avoiding a redundant LLM pass over the same evidence. Requires an LLM client
// (WithLLMClient). Disabled by default.
func WithGroundingCheck() Option {
	return func(o *options) {
		o.groundingCheck = true
	}
}

// WithGroundingFailOpen makes Search degrade gracefully when the grounding
// evidence evaluator (an LLM call) fails: instead of returning the error, Search
// logs a warning and returns the retrieved results unfiltered. Without it, a
// transient LLM failure in the evaluator fails the whole Search. Only meaningful
// together with WithGroundingCheck. Disabled by default (fail-closed).
func WithGroundingFailOpen() Option {
	return func(o *options) {
		o.groundingFailOpen = true
	}
}

// WithGroundingMinScore sets the grounding score threshold below which the
// verdict is considered not confident (default 0.4). This gates iterative
// re-retrieval only — whether SearchIterative reformulates and searches again —
// and does NOT control the relevance filtering/demotion of the evidence itself
// (that is WithGroundingMode). Only meaningful together with WithGroundingCheck.
func WithGroundingMinScore(minScore float64) Option {
	return func(o *options) {
		o.groundingMinScore = minScore
	}
}

// WithGroundingMode selects what the evaluator's relevance signal does to the
// evidence: retrieval.GroundingDemote (the default) keeps every retrieved
// document but ranks the irrelevant ones last — preserving recall@k while
// surfacing the grounded evidence first; retrieval.GroundingFilter drops the
// sections judged irrelevant — maximising list precision but truncating recall,
// which suits short-list RAG. Only meaningful together with WithGroundingCheck.
func WithGroundingMode(mode retrieval.GroundingMode) Option {
	return func(o *options) {
		o.groundingMode = mode
	}
}

// WithIterativeRetrieval enables grounding-driven re-retrieval in
// SearchIterative: when the evidence is not confidently grounded the query is
// reformulated and searched again, up to rounds times (rounds <= 0 means 1).
// Requires WithGroundingCheck and an LLM client.
func WithIterativeRetrieval(rounds int) Option {
	return func(o *options) {
		o.iterativeRetrieval = true
		if rounds > 0 {
			o.iterativeMaxRounds = rounds
		}
	}
}

// WithQueryDecomposition enables splitting a complex question into at most
// maxSubQueries sub-questions in SearchIterative, searching each and fusing
// their evidence. Requires an LLM client. maxSubQueries <= 0 keeps the default
// (3).
func WithQueryDecomposition(maxSubQueries int) Option {
	return func(o *options) {
		o.queryDecomposition = true
		if maxSubQueries > 0 {
			o.decompositionMaxSubQueries = maxSubQueries
		}
	}
}

// WithReranking enables LLM-based reranking of the fused search results before
// pagination: the retrieved candidates are reordered by relevance to the query,
// reusing the WithMaxTotalWords budget to bound the prompt size. Requires an LLM
// client (WithLLMClient). Disabled by default.
func WithReranking() Option {
	return func(o *options) {
		o.reranking = true
	}
}

// WithRerankWindow sets how many first fused candidates the reranker
// (WithReranking, WithLexicalReranking) orders, whatever the page size; the
// others follow in their fused order. By default the window is four times the
// page size, and at least 20. A wider window lets the reranker promote
// documents the fusion ranked low, at the cost of a longer prompt for the LLM
// reranker.
//
// Two bounds apply. The search fetches at least the window's candidates, up
// to 500, SearchPage included. The LLM reranker shows sections until the
// WithMaxTotalWords budget is spent, and the candidates past it keep their
// fused order. With the default 200 words per section, the default 8000 words
// cover about 40 full sections: shorter sections let more candidates in,
// results of several sections fewer. A wide window over long sections needs
// a larger budget to take effect.
func WithRerankWindow(n int) Option {
	return func(o *options) {
		o.rerankWindow = n
	}
}

// WithRelevanceModel runs the reranker (WithReranking) with a local relevance
// model instead of an LLM: each section is scored against the query, which
// costs no token and takes milliseconds. The evidence evaluator
// (WithGroundingCheck) uses it only when no LLM client serves the grounding
// stage, since the model's sufficiency verdict is less reliable than the
// LLM's. Query reformulation, decomposition and HyDE still need an LLM
// client.
func WithRelevanceModel(m retrieval.RelevanceModel) Option {
	return func(o *options) {
		o.relevanceModel = m
	}
}

// WithRelevanceGrounding makes the relevance model judge the evidence
// (WithGroundingCheck) even when an LLM client serves the grounding stage,
// typically to measure it against the LLM. Only meaningful with
// WithRelevanceModel.
func WithRelevanceGrounding() Option {
	return func(o *options) {
		o.relevanceGrounding = true
	}
}

// WithRelevanceThreshold sets the probability above which the relevance
// model judges a section relevant in the evidence evaluator (default
// retrieval.DefaultRelevanceThreshold). A threshold of 0 keeps every section:
// the evaluator then only produces the grounding verdict that gates iterative
// re-retrieval, and leaves the order of the results to the reranker. Only
// meaningful when the relevance model judges the evidence (see
// WithRelevanceModel and WithRelevanceGrounding).
func WithRelevanceThreshold(threshold float64) Option {
	return func(o *options) {
		o.relevanceThreshold = &threshold
	}
}

// WithRelevanceRerankWeight sets the share of the relevance model in the
// reranking score, between 0 (fusion order only) and 1 (model only). Default
// retrieval.DefaultRerankWeight. Only meaningful with WithRelevanceModel and
// WithReranking.
func WithRelevanceRerankWeight(weight float64) Option {
	return func(o *options) {
		o.relevanceWeight = weight
	}
}

// WithLexicalReranking enables model-free reranking of the fused search results
// before pagination. It reorders the candidates using only the query and the
// text already retrieved — BM25 with candidate-pool IDF, query-term coverage,
// term proximity and exact phrase match — blended with the fused score.
//
// Unlike WithReranking it needs no LLM client, issues no network call and costs
// microseconds rather than a round-trip, which makes it the reranking option
// that does not dominate search latency. Both can be enabled: the LLM
// reranker then runs, and the lexical one takes over for the searches whose
// profile skips StageRerank (see WithSearchProfile).
//
// Passing a zero LexicalWeights selects retrieval.DefaultLexicalWeights.
func WithLexicalReranking(weights retrieval.LexicalWeights) Option {
	return func(o *options) {
		o.lexicalReranking = true
		o.lexicalWeights = weights
	}
}

// WithLexicalRerankTokenizer overrides how the model-free reranker splits text
// into terms. The default, retrieval.SimpleTokenizer, is right for
// space-separated scripts; supply a segmenter here for a Chinese or Japanese
// corpus, where it would otherwise yield one term per sentence.
//
// Stemming analyzers were measured on this and rejected — see
// retrieval.SimpleTokenizer for the numbers.
func WithLexicalRerankTokenizer(tokenizer retrieval.Tokenizer) Option {
	return func(o *options) {
		o.lexicalTokenizer = tokenizer
	}
}

// WithSnapshotBoundary overrides the multipart boundary used by Backup/Restore.
func WithSnapshotBoundary(boundary string) Option {
	return func(o *options) {
		o.snapshotBoundary = boundary
	}
}

// WithIndex provides a ready-made index.Index, bypassing pipeline composition
// entirely (including the HyDE/Judge/dedup transformers). Mutually exclusive
// with WithIndexers. The caller owns and must close the index.
func WithIndex(idx index.Index) Option {
	return func(o *options) {
		o.index = idx
	}
}

// WithStore sets the document store. It is required. Build it with
// gorm.NewSQLiteStore or gorm.NewPostgresStore (or any ingest.Store). The
// caller owns and must close the store.
func WithStore(store ingest.Store) Option {
	return func(o *options) {
		o.store = store
	}
}

// WithTaskRunner provides a custom task.Runner implementation.
func WithTaskRunner(runner task.Runner) Option {
	return func(o *options) {
		o.taskRunner = runner
	}
}

// WithPersistentTasks enables a persistent, gorm-backed task runner that shares
// the document store's database. Pending indexing tasks — and tasks left
// running by a previous, interrupted process — are resumed on startup. It
// requires a gorm-backed store (gorm.NewSQLiteStore / gorm.NewPostgresStore)
// and a stable stagingDir where files awaiting indexing are kept across
// restarts (it must be a durable path, not a temporary directory). It is
// ignored when a runner is supplied explicitly with WithTaskRunner.
func WithPersistentTasks(stagingDir string) Option {
	return func(o *options) {
		o.persistentTasks = true
		o.stagingDir = stagingDir
	}
}

// WithCloseTimeout bounds how long Close waits for in-flight indexing tasks to
// drain before giving up (default 30s). A non-positive duration keeps the
// default.
func WithCloseTimeout(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.closeTimeout = d
		}
	}
}

// IndexFileOptions holds options for IndexFile calls.
type IndexFileOptions struct {
	Source      *url.URL
	ETag        string
	Collections []model.CollectionID
	// ImageBaseDir is the directory the relative image paths embedded in the
	// document resolve against (see WithIndexFileImageBaseDir).
	ImageBaseDir string
	// Metadata is arbitrary document metadata used for filtering at search time.
	Metadata map[string]any
	// OnProgress receives the progress of IndexFileSync (see
	// WithIndexFileProgress).
	OnProgress func(progress float32, message string)
}

// IndexFileOption configures an IndexFile call.
type IndexFileOption func(*IndexFileOptions)

// WithIndexFileSource sets the source URL for the indexed file.
func WithIndexFileSource(source *url.URL) IndexFileOption {
	return func(o *IndexFileOptions) {
		o.Source = source
	}
}

// WithIndexFileETag sets the ETag for the indexed file (used for deduplication).
func WithIndexFileETag(etag string) IndexFileOption {
	return func(o *IndexFileOptions) {
		o.ETag = etag
	}
}

// WithIndexFileImageBaseDir sets the directory the relative image paths
// embedded in the document resolve against — normally the directory of the
// file being indexed.
//
// Without it the directory is derived from the source, which is only correct
// when the source is the file's own path. An indexer storing anything else
// (a path relative to a repository root, an identifier from another scheme)
// must set it: image enrichment is best-effort, so an unresolvable directory
// costs the images of the document silently.
func WithIndexFileImageBaseDir(dir string) IndexFileOption {
	return func(o *IndexFileOptions) {
		o.ImageBaseDir = dir
	}
}

// WithIndexFileCollections associates the indexed file with the given collection IDs.
func WithIndexFileCollections(ids ...model.CollectionID) IndexFileOption {
	return func(o *IndexFileOptions) {
		o.Collections = ids
	}
}

// WithIndexFileProgress receives the progress of IndexFileSync: progress in
// [0, 1] and the last status message. IndexFile ignores it; its progress is
// read with TaskState.
func WithIndexFileProgress(fn func(progress float32, message string)) IndexFileOption {
	return func(o *IndexFileOptions) {
		o.OnProgress = fn
	}
}

// WithIndexFileMetadata attaches arbitrary metadata to the indexed document,
// used for metadata filtering at search time (see WithSearchFilter).
func WithIndexFileMetadata(metadata map[string]any) IndexFileOption {
	return func(o *IndexFileOptions) {
		o.Metadata = metadata
	}
}

// SearchOptions holds options for Search calls.
type SearchOptions struct {
	// MaxResults is the page size (number of results per page).
	MaxResults  int
	Collections []model.CollectionID
	// Filter restricts results to documents whose metadata matches every
	// condition. Requires a store implementing ingest.MetadataProvider (the
	// gorm stores do).
	Filter index.Filter
	// Cursor resumes pagination after a previous SearchPage (empty = first page).
	Cursor string
	// Facts adds the facts about the entities named by the query, at most
	// FactsLimit for each of them (see WithSearchFacts).
	Facts      bool
	FactsLimit int
	// Profile, when set, restricts the optional stages run for this search
	// (see WithSearchProfile).
	Profile *SearchProfile
}

// stageContext returns ctx carrying the stages allowed by the profile, or ctx
// itself when no profile is set.
func (o *SearchOptions) stageContext(ctx context.Context) context.Context {
	if o.Profile == nil {
		return ctx
	}

	stages := make([]string, 0, len(o.Profile.Stages))
	for _, s := range o.Profile.Stages {
		stages = append(stages, string(s))
	}

	return stagectx.WithAllowed(ctx, stages...)
}

// SearchOption configures a Search call.
type SearchOption func(*SearchOptions)

func newSearchOptions(funcs []SearchOption) *SearchOptions {
	opts := &SearchOptions{
		MaxResults: 5,
	}
	for _, fn := range funcs {
		fn(opts)
	}
	return opts
}

// WithSearchProfile restricts, for this search, the optional stages to those
// of the profile: a stage outside it is skipped even when configured. It never
// enables a stage the Codex was not configured with. Without a profile every
// configured stage runs.
func WithSearchProfile(profile SearchProfile) SearchOption {
	return func(o *SearchOptions) {
		o.Profile = &profile
	}
}

// WithSearchMaxResults sets the maximum number of search results (page size).
func WithSearchMaxResults(n int) SearchOption {
	return func(o *SearchOptions) {
		o.MaxResults = n
	}
}

// WithSearchCollections restricts the search to the given collection IDs.
func WithSearchCollections(ids ...model.CollectionID) SearchOption {
	return func(o *SearchOptions) {
		o.Collections = ids
	}
}

// WithSearchFilter restricts results to documents whose metadata satisfies the
// given filter (see index.Eq/Ne/Gt/Gte/Lt/Lte/In). Requires a store
// implementing ingest.MetadataProvider.
func WithSearchFilter(conditions ...index.Condition) SearchOption {
	return func(o *SearchOptions) {
		o.Filter = index.Filter(conditions)
	}
}

// WithSearchFacts adds to a SearchPage, or to the result of SearchIterative, the
// facts about the entities the query names: at most limit for each entity, or
// all of them when it is 0. It requires WithOntology.
//
// The results and their order do not change. The facts come from the documents
// the collections and the filter of the search allow, and only with the first
// page: they would be the same with the next ones. Search, which returns
// nothing but results, ignores this option.
//
// Names are recognized as ontology.About tells, without any LLM. The resolvers
// of the schema are asked for each group of words of the query, hundreds of
// times for a long one: they should answer from memory.
func WithSearchFacts(limit int) SearchOption {
	return func(o *SearchOptions) {
		o.Facts, o.FactsLimit = true, limit
	}
}

// WithSearchCursor resumes pagination after the given opaque cursor (the
// NextCursor returned by a previous SearchPage).
func WithSearchCursor(cursor string) SearchOption {
	return func(o *SearchOptions) {
		o.Cursor = cursor
	}
}

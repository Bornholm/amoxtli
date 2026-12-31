// Package amoxtli provides a multi-backend document indexing and
// file-ingestion library: full-text search (bleve), vector search
// (sqlite-vec), weighted result merging, markdown chunking, file
// conversion and snapshot/restore of indexes.
package amoxtli

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"time"

	"github.com/bornholm/amoxtli/backup"
	"github.com/bornholm/amoxtli/blob"
	"github.com/bornholm/amoxtli/index/pipeline"
	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/internal/indexable"
	"github.com/bornholm/amoxtli/internal/stagectx"
	"github.com/bornholm/amoxtli/llmx"
	"github.com/bornholm/amoxtli/markdown/imagetext"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/retrieval"
	"github.com/bornholm/amoxtli/sourcecode"
	"github.com/bornholm/amoxtli/task"
	taskGorm "github.com/bornholm/amoxtli/task/gorm"
	taskMemory "github.com/bornholm/amoxtli/task/memory"
	"github.com/bornholm/amoxtli/telemetry"
	"github.com/bornholm/amoxtli/vision"

	"github.com/bornholm/amoxtli/index"
	"github.com/pkg/errors"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

// gormDBProvider is satisfied by the gorm-backed store, exposing the shared
// *gorm.DB used to build the persistent task runner (WithPersistentTasks).
type gormDBProvider interface {
	DB() *gorm.DB
}

// Codex is the main embedded instance: a store, index pipeline and task
// runner behind a single API.
type Codex struct {
	manager           *ingest.Manager
	index             index.Index
	store             ingest.Store
	blobs             blob.Store
	sourceCode        *sourcecode.Registry
	taskRunner        task.Runner
	evaluator         retrieval.EvidenceEvaluator
	groundingFailOpen bool
	groundingMode     retrieval.GroundingMode
	orchestrator      *retrieval.Orchestrator
	answerer          *retrieval.Answerer
	facts             *ingest.Facts
	snapshotBoundary  string
	cancel            context.CancelFunc
	runnerDone        chan struct{}
	closeTimeout      time.Duration
}

// New creates a new embedded Codex instance.
//
// A store (WithStore) and an index (WithIndex or WithIndexers) are required;
// build them with the dedicated constructors, e.g. gorm.NewSQLiteStore /
// gorm.NewPostgresStore for the store and bleve.OpenOrCreate /
// sqlitevec.NewIndex / postgres.NewIndex for the indexers. The caller owns
// the resources it constructs and must Close them; Codex.Close only stops the
// task runner.
func New(ctx context.Context, funcs ...Option) (*Codex, error) {
	opts := defaultOptions()
	for _, fn := range funcs {
		fn(opts)
	}

	codex := &Codex{
		snapshotBoundary: opts.snapshotBoundary,
		sourceCode:       opts.sourceCode,
	}

	store := opts.store
	if store == nil {
		return nil, errors.New("amoxtli: WithStore is required")
	}

	// Wrap the LLM clients (default and per-stage) with the OpenTelemetry
	// decorator before they are handed to the pipeline transformers, evaluator
	// and reranker, so all of their calls are instrumented.
	if opts.observability {
		if opts.llmClient != nil {
			opts.llmClient = llmx.NewObservableClient(opts.llmClient)
		}
		for stage, client := range opts.stageClients {
			opts.stageClients[stage] = llmx.NewObservableClient(client)
		}
	}

	idx := opts.index
	taskRunner := opts.taskRunner

	if idx == nil {
		if len(opts.indexers) == 0 {
			return nil, errors.New("amoxtli: WithIndex or WithIndexers is required")
		}

		weightedIndexes := pipeline.WeightedIndexes{}
		for _, indexer := range opts.indexers {
			weightedIndexes[pipeline.NewIdentifiedIndex(indexer.ID, indexer.Index)] = indexer.Weight
		}

		pipelineOpts := []pipeline.OptionFunc{}
		if hydeClient := opts.clientFor(StageHyDE); !opts.disableHyDE && hydeClient != nil {
			if lister, ok := store.(pipeline.CollectionLister); ok {
				pipelineOpts = append(pipelineOpts,
					pipeline.WithQueryTransformers(
						pipeline.NewHyDEQueryTransformer(hydeClient, lister),
					),
				)
			}
		}

		if translateClient := opts.clientFor(StageTranslate); opts.queryTranslation && translateClient != nil {
			if lister, ok := store.(pipeline.CollectionLanguageLister); ok {
				pipelineOpts = append(pipelineOpts,
					pipeline.WithQueryTransformers(
						pipeline.NewTranslateQueryTransformer(translateClient, lister,
							pipeline.WithMaxTargetLanguages(opts.translationMaxLangs)),
					),
				)
			} else {
				slog.WarnContext(ctx, "query translation requested but the store cannot list corpus languages, ignoring it")
			}
		}

		resultsTransformers := []pipeline.ResultsTransformer{
			pipeline.NewDuplicateContentResultsTransformer(store),
		}
		// When grounding is enabled the fused EvidenceEvaluator takes over
		// relevance filtering (applied by Search and the orchestrator), so the
		// Judge transformer is left out of the pipeline to avoid a redundant LLM
		// pass over the same evidence.
		if judgeClient := opts.clientFor(StageJudge); !opts.disableJudge && judgeClient != nil && !opts.groundingCheck {
			resultsTransformers = append(resultsTransformers,
				pipeline.NewJudgeResultsTransformer(judgeClient, store, opts.maxTotalWords,
					pipeline.WithJudgeMaxSectionWords(opts.maxSectionWords)),
			)
		}
		pipelineOpts = append(pipelineOpts,
			pipeline.WithResultsTransformers(resultsTransformers...),
		)

		idx = pipeline.NewIndex(weightedIndexes, pipelineOpts...)
	}

	managerOpts := []ingest.ManagerOptionFunc{
		ingest.WithManagerMaxWordPerSection(opts.maxWordsPerSection),
	}

	if taskRunner == nil {
		if opts.persistentTasks {
			if opts.stagingDir == "" {
				return nil, errors.New("amoxtli: WithPersistentTasks requires a non-empty staging directory")
			}

			provider, ok := store.(gormDBProvider)
			if !ok {
				return nil, errors.New("amoxtli: WithPersistentTasks requires a gorm-backed store (gorm.NewSQLiteStore / gorm.NewPostgresStore)")
			}

			taskRunner = taskGorm.NewTaskRunner(
				provider.DB(),
				opts.taskParallelism,
				60*time.Minute,
				10*time.Minute,
			)

			// A resumed IndexFile task must find its staged file after a restart,
			// so the staging directory must be stable rather than per-process.
			managerOpts = append(managerOpts, ingest.WithManagerStagingDir(opts.stagingDir))
		} else {
			taskRunner = taskMemory.NewTaskRunner(
				opts.taskParallelism,
				60*time.Minute,
				10*time.Minute,
			)
		}
	}

	if opts.fileConverter != nil {
		managerOpts = append(managerOpts, ingest.WithManagerFileConverter(opts.fileConverter))
	}
	if opts.sourceCode != nil {
		managerOpts = append(managerOpts, ingest.WithManagerSourceCode(opts.sourceCode))
	}
	if opts.blobs != nil {
		managerOpts = append(managerOpts, ingest.WithManagerBlobStore(opts.blobs))
	}
	if opts.imageEnrichment {
		enrichOptions := opts.imageEnrichOptions

		// A blob store declared on the codex feeds the enrichment, unless the
		// caller gave it one of its own.
		if opts.blobs != nil && imagetext.NewOptions(enrichOptions...).Blobs == nil {
			enrichOptions = append(
				[]imagetext.OptionFunc{imagetext.WithBlobStore(opts.blobs)},
				enrichOptions...,
			)
		}

		// Without an explicit describer, the codex LLM client serves as the
		// vision model — it must then accept image attachments. With neither,
		// a blob store alone still stores and references the images, without
		// describing them.
		if enrich := imagetext.NewOptions(enrichOptions...); enrich.Describer == nil {
			switch {
			case opts.llmClient != nil:
				enrichOptions = append(
					[]imagetext.OptionFunc{imagetext.WithDescriber(vision.NewLLMDescriber(opts.llmClient))},
					enrichOptions...,
				)
			case enrich.Blobs == nil:
				return nil, errors.New("amoxtli: WithImageEnrichment requires imagetext.WithDescriber, WithLLMClient or a blob store")
			}
		}

		managerOpts = append(managerOpts, ingest.WithManagerImageEnrichment(imagetext.New(enrichOptions...)))
	}
	var reranker stagedReranker
	if opts.reranking && opts.relevanceModel != nil {
		reranker.llm = retrieval.NewModelReranker(opts.relevanceModel, store,
			retrieval.WithRerankMaxSectionWords(opts.maxSectionWords),
			retrieval.WithRerankWeight(opts.relevanceWeight))
	} else if rerankClient := opts.clientFor(StageRerank); opts.reranking && rerankClient != nil {
		reranker.llm = retrieval.NewLLMReranker(rerankClient, store, opts.maxTotalWords,
			retrieval.WithMaxSectionWords(opts.maxSectionWords))
	}
	if opts.lexicalReranking {
		lexicalOpts := []retrieval.LexicalOption{}
		if opts.lexicalWeights != (retrieval.LexicalWeights{}) {
			lexicalOpts = append(lexicalOpts, retrieval.WithLexicalWeights(opts.lexicalWeights))
		}
		if opts.lexicalTokenizer != nil {
			lexicalOpts = append(lexicalOpts, retrieval.WithTokenizer(opts.lexicalTokenizer))
		}
		reranker.lexical = retrieval.NewLexicalReranker(store, lexicalOpts...)
	}
	if reranker.llm != nil || reranker.lexical != nil {
		managerOpts = append(managerOpts, ingest.WithManagerReranker(&reranker), ingest.WithManagerRerankWindow(opts.rerankWindow))
	}

	facts, err := newFacts(opts, store)
	if err != nil {
		return nil, err
	}
	if facts != nil {
		managerOpts = append(managerOpts, ingest.WithManagerFacts(facts))
	}

	manager := ingest.NewManager(store, idx, taskRunner, managerOpts...)
	manager.RegisterHandlers(taskRunner)

	// Start task runner. runnerDone is closed once Run returns, which the
	// memory runner does only after in-flight tasks have drained — Close waits
	// on it (bounded by closeTimeout) for a graceful shutdown.
	runnerCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	runnerDone := make(chan struct{})
	go func() {
		defer close(runnerDone)
		if err := taskRunner.Run(runnerCtx); err != nil && !errors.Is(err, context.Canceled) {
			slog.ErrorContext(runnerCtx, "amoxtli task runner stopped", slog.Any("error", err))
		}
	}()

	codex.manager = manager
	codex.index = idx
	codex.store = store
	codex.blobs = opts.blobs
	codex.taskRunner = taskRunner
	codex.facts = facts

	// The fused evidence evaluator (relevance filtering + grounding verdict) is
	// shared across Search (filtering), CheckGrounding (verdict) and the
	// orchestrator/SearchIterative (both). It replaces the pipeline Judge when
	// enabled. The LLM keeps it whenever a grounding client is configured: the
	// local model's sufficiency head is overconfident (it answers "complete"
	// and never asks for another round), so it judges only without an LLM.
	// WithRelevanceGrounding asks for the model all the same.
	groundingClient := opts.clientFor(StageGrounding)
	useModel := opts.relevanceModel != nil && (groundingClient == nil || opts.relevanceGrounding)
	if opts.groundingCheck && groundingClient != nil && !useModel {
		codex.evaluator = retrieval.NewLLMEvidenceEvaluator(groundingClient, store, opts.maxTotalWords,
			retrieval.WithMaxSectionWords(opts.maxSectionWords))
	} else if opts.groundingCheck && useModel {
		evaluatorOpts := []retrieval.ModelEvaluatorOption{retrieval.WithModelMaxSectionWords(opts.maxSectionWords)}
		if opts.relevanceThreshold != nil {
			evaluatorOpts = append(evaluatorOpts, retrieval.WithRelevanceThreshold(*opts.relevanceThreshold))
		}
		codex.evaluator = retrieval.NewModelEvidenceEvaluator(opts.relevanceModel, store, evaluatorOpts...)
	}
	codex.groundingFailOpen = opts.groundingFailOpen
	codex.groundingMode = opts.groundingMode
	codex.orchestrator = newOrchestrator(opts, manager, codex.evaluator)
	if answerClient := opts.clientFor(StageAnswer); answerClient != nil {
		codex.answerer = retrieval.NewAnswerer(answerClient, store)
	}

	codex.cancel = cancel
	codex.runnerDone = runnerDone
	codex.closeTimeout = opts.closeTimeout

	return codex, nil
}

// newOrchestrator builds the explicit re-retrieval orchestrator (used by
// SearchIterative) wired to the ingest manager's Search. When evaluator is nil
// and no decomposition/reformulation is enabled it degrades to a plain search.
func newOrchestrator(opts *options, manager *ingest.Manager, evaluator retrieval.EvidenceEvaluator) *retrieval.Orchestrator {
	searchFn := func(ctx context.Context, query string, maxResults int, collections []model.CollectionID) ([]*index.SearchResult, error) {
		ingestOpts := []ingest.SearchOptionFunc{
			ingest.WithSearchMaxResults(maxResults),
		}
		if len(collections) > 0 {
			ingestOpts = append(ingestOpts, ingest.WithSearchCollections(collections...))
		}
		if filter := iterativeFilter(ctx); len(filter) > 0 {
			ingestOpts = append(ingestOpts, ingest.WithSearchFilter(filter))
		}
		res, err := manager.Search(ctx, query, ingestOpts...)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		return res.Results, nil
	}

	orchestratorOpts := []retrieval.OrchestratorOption{}
	if evaluator != nil {
		orchestratorOpts = append(orchestratorOpts,
			retrieval.WithEvidenceEvaluator(evaluator),
			retrieval.WithGroundingMinScore(opts.groundingMinScore),
			retrieval.WithGroundingMode(opts.groundingMode),
		)
	}
	if reformulateClient := opts.clientFor(StageReformulate); opts.iterativeRetrieval && reformulateClient != nil {
		orchestratorOpts = append(orchestratorOpts,
			retrieval.WithQueryReformulator(retrieval.NewLLMQueryReformulator(reformulateClient)),
			retrieval.WithMaxRounds(opts.iterativeMaxRounds),
		)
	}
	if decomposeClient := opts.clientFor(StageDecompose); opts.queryDecomposition && decomposeClient != nil {
		orchestratorOpts = append(orchestratorOpts,
			retrieval.WithQueryDecomposer(
				retrieval.NewLLMQueryDecomposer(decomposeClient, opts.decompositionMaxSubQueries),
			),
		)
	}

	return retrieval.NewOrchestrator(searchFn, orchestratorOpts...)
}

// IndexFile indexes a file into the given collection.
// Returns a task.ID that can be used to track progress via TaskState.
func (c *Codex) IndexFile(ctx context.Context, collectionID model.CollectionID, filename string, r io.Reader, funcs ...IndexFileOption) (task.ID, error) {
	taskID, err := c.manager.IndexFile(ctx, filename, r, indexFileOptions(collectionID, funcs)...)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return taskID, nil
}

// IndexFileSync indexes a file into the given collection within the call,
// without going through the task runner: the document is searchable as soon as
// it returns, and no staging directory is involved. It is meant for callers
// distributing the indexing work themselves, e.g. across several processes;
// see WithIndexFileProgress to follow its progress.
func (c *Codex) IndexFileSync(ctx context.Context, collectionID model.CollectionID, filename string, r io.Reader, funcs ...IndexFileOption) error {
	if err := c.manager.IndexFileSync(ctx, filename, r, indexFileOptions(collectionID, funcs)...); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

func indexFileOptions(collectionID model.CollectionID, funcs []IndexFileOption) []ingest.IndexFileOptionFunc {
	opts := &IndexFileOptions{
		Collections: []model.CollectionID{collectionID},
	}
	for _, fn := range funcs {
		fn(opts)
	}

	ingestOpts := []ingest.IndexFileOptionFunc{
		ingest.WithIndexFileCollections(opts.Collections...),
	}
	if opts.Source != nil {
		ingestOpts = append(ingestOpts, ingest.WithIndexFileSource(opts.Source))
	}
	if opts.ETag != "" {
		ingestOpts = append(ingestOpts, ingest.WithIndexFileETag(opts.ETag))
	}
	if opts.ImageBaseDir != "" {
		ingestOpts = append(ingestOpts, ingest.WithIndexFileImageBaseDir(opts.ImageBaseDir))
	}
	if len(opts.Metadata) > 0 {
		ingestOpts = append(ingestOpts, ingest.WithIndexFileMetadata(opts.Metadata))
	}
	if opts.OnProgress != nil {
		ingestOpts = append(ingestOpts, ingest.WithIndexFileProgress(opts.OnProgress))
	}

	return ingestOpts
}

// searchCandidatePool is the fused candidate window fetched by SearchPage so
// that cursor pagination works from the first page onward.
const searchCandidatePool = 100

// SearchPage is a page of search results together with the opaque cursor used
// to fetch the next page (empty when the last page has been reached).
type SearchPage struct {
	Results    []*index.SearchResult
	NextCursor string
	// Grounding is the sufficiency verdict computed by the evidence evaluator
	// during this search (nil when grounding is not configured or the evaluator
	// failed under fail-open). It is the same verdict CheckGrounding would
	// return, exposed here so callers need not re-run the evaluation.
	Grounding *retrieval.GroundingResult
	// Facts are those about the entities named by the query, in its order, when
	// asked for with WithSearchFacts.
	Facts []ontology.EntityFacts
}

// Search performs a semantic search across the indexed documents. It returns a
// single page of results (metadata filtering via WithSearchFilter and reranking
// via WithReranking still apply); use SearchPage when the pagination cursor is
// needed.
func (c *Codex) Search(ctx context.Context, query string, funcs ...SearchOption) ([]*index.SearchResult, error) {
	// candidatePool 0: let the Manager size the pool (cheap for plain searches,
	// larger automatically when a filter/reranker is active).
	page, err := c.searchPage(ctx, query, 0, newSearchOptions(funcs))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return page.Results, nil
}

// SearchPage performs a search and returns a page of results plus the cursor to
// resume from (WithSearchCursor). It supports metadata filtering
// (WithSearchFilter), reranking (WithReranking) and cursor pagination. Unlike
// Search it always over-fetches a bounded candidate window so that a next
// cursor can be produced from the first page.
func (c *Codex) SearchPage(ctx context.Context, query string, funcs ...SearchOption) (*SearchPage, error) {
	opts := newSearchOptions(funcs)

	// Before the search, which costs more, for a mistake to show at once.
	facts, err := c.searchFacts(ctx, query, opts)
	if err != nil {
		return nil, err
	}

	page, err := c.searchPage(ctx, query, searchCandidatePool, opts)
	if err != nil {
		return nil, err
	}
	page.Facts = facts

	return page, nil
}

func (c *Codex) searchPage(ctx context.Context, query string, candidatePool int, opts *SearchOptions) (page *SearchPage, err error) {
	start := time.Now()
	ctx, span := telemetry.Tracer().Start(ctx, "amoxtli.Search",
		trace.WithAttributes(attribute.Int(telemetry.AttrQueryLength, len(query))),
	)
	defer func() {
		instruments := telemetry.Metrics()
		if instruments.SearchDuration != nil {
			instruments.SearchDuration.Record(ctx, time.Since(start).Seconds())
		}
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		} else if page != nil {
			span.SetAttributes(attribute.Int(telemetry.AttrResultCount, len(page.Results)))
			if instruments.SearchResults != nil {
				instruments.SearchResults.Add(ctx, int64(len(page.Results)))
			}
		}
		span.End()
	}()

	ctx = opts.stageContext(ctx)

	ingestOpts := []ingest.SearchOptionFunc{
		ingest.WithSearchMaxResults(opts.MaxResults),
	}
	if len(opts.Collections) > 0 {
		ingestOpts = append(ingestOpts, ingest.WithSearchCollections(opts.Collections...))
	}
	if len(opts.Filter) > 0 {
		ingestOpts = append(ingestOpts, ingest.WithSearchFilter(opts.Filter))
	}
	if opts.Cursor != "" {
		ingestOpts = append(ingestOpts, ingest.WithSearchCursor(opts.Cursor))
	}
	if candidatePool > 0 {
		ingestOpts = append(ingestOpts, ingest.WithSearchCandidatePoolSize(candidatePool))
	}

	res, err := c.manager.Search(ctx, query, ingestOpts...)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	results := res.Results

	// When grounding is enabled the Judge is out of the pipeline; the evidence
	// evaluator provides the relevance filtering here instead. Its grounding
	// verdict is surfaced on the returned page so callers get it without a
	// second, redundant evaluation (see CheckGrounding for the standalone form).
	var grounding *retrieval.GroundingResult
	if c.evaluator != nil && !stagectx.Skipped(ctx, retrieval.StageGrounding) {
		evaluation, err := c.evaluator.Evaluate(ctx, query, results)
		if err != nil {
			// Fail-open: a transient evaluator (LLM) failure returns the
			// retrieved results unfiltered rather than failing the whole Search.
			if c.groundingFailOpen {
				slog.WarnContext(ctx, "amoxtli: grounding evaluation failed, returning unfiltered results (fail-open)", slog.Any("error", errors.WithStack(err)))
				return &SearchPage{Results: results, NextCursor: res.NextCursor}, nil
			}
			return nil, errors.WithStack(err)
		}
		// Honor the configured grounding mode (WithGroundingMode), consistent
		// with the orchestrator used by SearchIterative: GroundingDemote keeps
		// every retrieved document but ranks the irrelevant ones last
		// (preserving recall@k), while GroundingFilter (default) drops them.
		if c.groundingMode == retrieval.GroundingDemote {
			results = retrieval.DemoteIrrelevant(results, evaluation.Relevant)
		} else {
			results = retrieval.FilterRelevant(results, evaluation.Relevant)
		}
		g := evaluation.Grounding
		grounding = &g
	}

	return &SearchPage{Results: results, NextCursor: res.NextCursor, Grounding: grounding}, nil
}

// CheckGrounding evaluates whether the given search results support a reliable,
// grounded answer to the query, returning a verdict (status + score +
// explanation). It is a standalone step, fully decoupled from Search: run Search
// first, then pass its results here to decide whether to trust them or abstain.
// Requires WithGroundingCheck and an LLM client; otherwise it returns an error.
func (c *Codex) CheckGrounding(ctx context.Context, query string, results []*index.SearchResult) (*retrieval.GroundingResult, error) {
	if c.evaluator == nil {
		return nil, errors.New("amoxtli: grounding not configured (use WithLLMClient and WithGroundingCheck)")
	}

	evaluation, err := c.evaluator.Evaluate(ctx, query, results)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	result := &evaluation.Grounding

	return result, nil
}

// SearchIterative runs the explicit re-retrieval orchestration on top of Search:
// optional query decomposition and, when a grounding checker and reformulator
// are configured, grounding-gated iterative re-retrieval. It returns the fused
// evidence together with the final grounding verdict (retrieval.Result). It is a
// separate entry point from Search (which stays a plain, single-shot retrieval)
// and from CheckGrounding; with none of the orchestration options enabled it is
// equivalent to Search.
func (c *Codex) SearchIterative(ctx context.Context, query string, funcs ...SearchOption) (*retrieval.Result, error) {
	opts := newSearchOptions(funcs)

	facts, err := c.searchFacts(ctx, query, opts)
	if err != nil {
		return nil, err
	}

	// The orchestrator's search function only takes collections: the filter
	// reaches it through the context.
	ctx = withIterativeFilter(opts.stageContext(ctx), opts.Filter)

	result, err := c.orchestrator.Search(ctx, query, opts.MaxResults, opts.Collections)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	result.Facts = facts

	return result, nil
}

// GetSectionsByIDs returns the sections matching the given IDs, typically
// used to retrieve the content behind search results.
func (c *Codex) GetSectionsByIDs(ctx context.Context, ids []model.SectionID) (map[model.SectionID]model.Section, error) {
	sections, err := c.store.GetSectionsByIDs(ctx, ids)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return sections, nil
}

// TaskState returns the current state of an indexing task.
func (c *Codex) TaskState(ctx context.Context, id task.ID) (*task.State, error) {
	state, err := c.taskRunner.GetTaskState(ctx, id)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return state, nil
}

// ListTasks returns the headers of every task known to the runner.
func (c *Codex) ListTasks(ctx context.Context) ([]task.StateHeader, error) {
	headers, err := c.taskRunner.ListTasks(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return headers, nil
}

// CancelTask cancels a scheduled or running task.
func (c *Codex) CancelTask(ctx context.Context, id task.ID) error {
	if err := c.taskRunner.CancelTask(ctx, id); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// CreateCollection creates a new collection and returns its ID.
func (c *Codex) CreateCollection(ctx context.Context, label string) (model.CollectionID, error) {
	coll, err := c.store.CreateCollection(ctx, label)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return coll.ID(), nil
}

// DeleteBySource removes all documents and index entries for the given source URL.
func (c *Codex) DeleteBySource(ctx context.Context, source *url.URL) error {
	if err := c.index.DeleteBySource(ctx, source); err != nil {
		return errors.WithStack(err)
	}

	if err := c.store.DeleteDocumentBySource(ctx, source); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// CleanupIndex schedules a cleanup of orphaned documents and obsolete index entries.
func (c *Codex) CleanupIndex(ctx context.Context, collections ...model.CollectionID) (task.ID, error) {
	taskID, err := c.manager.CleanupIndex(ctx, collections...)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return taskID, nil
}

// ReindexCollection schedules a rebuild of the index for a single collection.
func (c *Codex) ReindexCollection(ctx context.Context, collectionID model.CollectionID) (task.ID, error) {
	taskID, err := c.manager.ReindexCollection(ctx, collectionID)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return taskID, nil
}

// Reindex schedules a rebuild of the whole index.
func (c *Codex) Reindex(ctx context.Context) (task.ID, error) {
	taskID, err := c.manager.Reindex(ctx)
	if err != nil {
		return "", errors.WithStack(err)
	}

	return taskID, nil
}

// Backup streams a snapshot of the indexes, the document store and — when one is
// configured — the blob store, as a multipart archive. The indexes that can be
// made again from the documents, such as the full-text one, are left out:
// Restore does it.
func (c *Codex) Backup(ctx context.Context) (io.ReadCloser, error) {
	reader, err := c.compositeSnapshotable(ctx).GenerateSnapshot(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return reader, nil
}

// Restore synchronously restores a snapshot previously produced by Backup.
func (c *Codex) Restore(ctx context.Context, r io.Reader) error {
	if err := c.compositeSnapshotable(ctx).RestoreSnapshot(ctx, r); err != nil {
		return errors.WithStack(err)
	}

	if err := c.restoreIndexes(ctx); err != nil {
		return errors.Wrap(err, "documents restored, but not every index")
	}

	// Facts are derived from the documents, so the snapshot has none.
	if c.facts != nil {
		if _, err := c.facts.Rebuild(ctx, c.store); err != nil {
			return errors.Wrap(err, "documents restored, but not their facts")
		}
	}

	return nil
}

// restoreBatchSize bounds the documents held in memory to index them again.
const restoreBatchSize = 50

// restoreIndexes indexes the stored documents in the indexes that a snapshot
// leaves out, such as the full-text one.
func (c *Codex) restoreIndexes(ctx context.Context) error {
	restorable, ok := c.index.(backup.Restorable)
	if !ok {
		return nil
	}
	if conditional, ok := c.index.(backup.ConditionallyRestorable); ok && !conditional.Restorable() {
		return nil
	}

	batch := make([]model.Document, 0, restoreBatchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := restorable.RestoreDocuments(ctx, batch); err != nil {
			return errors.WithStack(err)
		}
		batch = batch[:0]
		return nil
	}

	if err := ingest.WalkDocuments(ctx, c.store, nil, func(doc model.PersistedDocument) error {
		doc, err := indexable.Document(doc, c.sourceCode)
		if err != nil {
			return errors.WithStack(err)
		}
		if batch = append(batch, doc); len(batch) < restoreBatchSize {
			return nil
		}
		return flush()
	}); err != nil {
		return errors.WithStack(err)
	}

	return flush()
}

func (c *Codex) compositeSnapshotable(ctx context.Context) *backup.Composite {
	snapshotables := make([]backup.IdentifiedSnapshotable, 0)

	if snapshotableIndex, ok := c.index.(backup.Snapshotable); ok {
		snapshotables = append(snapshotables, backup.WithSnapshotID("index-v1", snapshotableIndex))
	} else if _, ok := c.index.(backup.Restorable); !ok {
		slog.WarnContext(ctx, "index left out of the snapshots: its documents must be indexed again after a restore")
	}

	if snapshotableStore, ok := c.store.(backup.Snapshotable); ok {
		snapshotables = append(snapshotables, backup.WithSnapshotID("store-v1", snapshotableStore))
	}

	// Documents reference their images by hash: restoring the documents without
	// the blobs would leave dead references, so the two travel together.
	if c.blobs != nil {
		snapshotables = append(snapshotables, backup.WithSnapshotID("blobs-v1", blob.NewSnapshotter(c.blobs)))
	}

	return backup.ComposeSnapshots(c.snapshotBoundary, snapshotables...)
}

// Manager returns the underlying ingest.Manager for advanced usage.
func (c *Codex) Manager() *ingest.Manager {
	return c.manager
}

// Index returns the underlying index.Index for advanced usage.
func (c *Codex) Index() index.Index {
	return c.index
}

// Blobs returns the configured blob store (WithBlobStore), or nil. Consumers
// use it to serve back the images referenced by `amoxtli://images/<hash>` in
// the content of the sections they retrieve.
func (c *Codex) Blobs() blob.Store {
	return c.blobs
}

// Close stops the task runner, waiting up to the configured close timeout
// (WithCloseTimeout, default 30s) for in-flight indexing tasks to drain, then
// removes the ingestion staging directory. Resources passed in through
// WithStore, WithIndex/WithIndexers and WithTaskRunner are owned by the caller
// and must be closed by them.
func (c *Codex) Close() error {
	if c.cancel != nil {
		c.cancel()
	}

	// Wait for the task runner to drain in-flight tasks, bounded by the timeout.
	if c.runnerDone != nil {
		timeout := c.closeTimeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}

		timer := time.NewTimer(timeout)
		defer timer.Stop()

		select {
		case <-c.runnerDone:
		case <-timer.C:
			slog.Warn("amoxtli: task runner drain timed out on Close", slog.Duration("timeout", timeout))
		}
	}

	// Best-effort staging directory cleanup: after a graceful drain no task
	// still needs its staged file.
	if c.manager != nil {
		if err := c.manager.CleanupTempDir(); err != nil {
			slog.Warn("amoxtli: could not remove staging directory on Close", slog.Any("error", errors.WithStack(err)))
		}
	}

	return nil
}

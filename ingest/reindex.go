package ingest

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/internal/indexable"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/sourcecode"
	"github.com/bornholm/amoxtli/task"
	"github.com/pkg/errors"
)

const TaskTypeReindex task.Type = "reindex"

type reindexTaskPayload struct {
	CollectionID model.CollectionID `json:"collectionID"`
}

// ReindexTask rebuilds the index from the stored documents.
// An empty CollectionID reindexes the whole store.
type ReindexTask struct {
	id           task.ID
	collectionID model.CollectionID
}

// MarshalJSON implements [task.Task].
func (t *ReindexTask) MarshalJSON() ([]byte, error) {
	payload := reindexTaskPayload{
		CollectionID: t.collectionID,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return data, nil
}

// UnmarshalJSON implements [task.Task].
func (t *ReindexTask) UnmarshalJSON(data []byte) error {
	var payload reindexTaskPayload

	if err := json.Unmarshal(data, &payload); err != nil {
		return errors.WithStack(err)
	}

	t.collectionID = payload.CollectionID

	return nil
}

// ID implements [task.Task].
func (t *ReindexTask) ID() task.ID {
	return t.id
}

// Type implements [task.Task].
func (t *ReindexTask) Type() task.Type {
	return TaskTypeReindex
}

// CollectionID returns the collection ID to reindex (empty means all).
func (t *ReindexTask) CollectionID() model.CollectionID {
	return t.collectionID
}

// NewReindexTask creates a task reindexing a single collection,
// or the whole store if collectionID is empty.
func NewReindexTask(collectionID model.CollectionID) *ReindexTask {
	return &ReindexTask{
		id:           task.NewID(),
		collectionID: collectionID,
	}
}

var _ task.Task = &ReindexTask{}

// ReindexTaskFactory rebuilds a ReindexTask from its persisted payload, used by
// persistent task runners to resume or fetch the task.
func ReindexTaskFactory(id task.ID, payload []byte) (task.Task, error) {
	t := &ReindexTask{id: id}
	if err := t.UnmarshalJSON(payload); err != nil {
		return nil, errors.WithStack(err)
	}
	return t, nil
}

type ReindexHandler struct {
	store             Store
	index             index.Index
	maxWordPerSection int
	facts             *Facts
	sourceCode        *sourcecode.Registry
}

// ReindexHandlerOptionFunc configures a ReindexHandler.
type ReindexHandlerOptionFunc func(h *ReindexHandler)

// WithReindexHandlerFacts extracts again the facts of the documents. A nil value
// disables it.
func WithReindexHandlerFacts(facts *Facts) ReindexHandlerOptionFunc {
	return func(h *ReindexHandler) {
		h.facts = facts
	}
}

// WithReindexHandlerSourceCode tells the languages of the source code the store
// may hold, besides the built-in ones.
func WithReindexHandlerSourceCode(registry *sourcecode.Registry) ReindexHandlerOptionFunc {
	return func(h *ReindexHandler) {
		h.sourceCode = registry
	}
}

func NewReindexHandler(store Store, idx index.Index, maxWordPerSection int, funcs ...ReindexHandlerOptionFunc) *ReindexHandler {
	handler := &ReindexHandler{
		store:             store,
		index:             idx,
		maxWordPerSection: maxWordPerSection,
	}

	for _, fn := range funcs {
		fn(handler)
	}

	return handler
}

// Handle implements [task.Handler].
func (h *ReindexHandler) Handle(ctx context.Context, tsk task.Task, events chan task.Event) error {
	slog.DebugContext(ctx, "reindex handler started")

	select {
	case <-ctx.Done():
		slog.DebugContext(ctx, "reindex handler context cancelled at start")
		return errors.WithStack(ctx.Err())
	default:
	}

	reindexTask, ok := tsk.(*ReindexTask)
	if !ok {
		return errors.Errorf("unexpected task type '%T'", tsk)
	}

	collectionID := reindexTask.collectionID

	slog.DebugContext(ctx, "reindex handler sending first event")
	events <- task.NewEvent(task.WithMessage("retrieving total documents"))
	slog.DebugContext(ctx, "reindex handler first event sent")

	// Get all documents (optionally filtered by collection)
	limit := 1
	page := 1
	var totalDocuments int64

	var err error
	var total int64

	// First, get the total count
	if collectionID != "" {
		_, total, err = h.store.QueryDocumentsByCollectionID(ctx, collectionID, QueryDocumentsOptions{
			Limit:      &limit,
			Page:       &page,
			HeaderOnly: true,
		})
	} else {
		_, total, err = h.store.QueryDocuments(ctx, QueryDocumentsOptions{
			Limit:      &limit,
			Page:       &page,
			HeaderOnly: true,
		})
	}

	if err != nil {
		return errors.Wrap(err, "could not query documents")
	}
	totalDocuments = total

	if totalDocuments == 0 {
		events <- task.NewEvent(task.WithMessage("no document to reindex"), task.WithProgress(1))
		return nil
	}

	// First, delete all existing index entries
	events <- task.NewEvent(task.WithMessage("deleting existing index entries"))

	var collections []model.CollectionID
	if collectionID != "" {
		collections = []model.CollectionID{collectionID}
	}

	const progressStep = 50

	deletedCount := 0

	err = WalkDocumentHeaders(ctx, h.store, collections, QueryDocumentsOptions{}, func(doc model.PersistedDocument) error {
		if err := ctx.Err(); err != nil {
			return errors.WithStack(err)
		}

		if err := h.index.DeleteBySource(ctx, doc.Source()); err != nil {
			slog.ErrorContext(ctx, "could not delete index entries for document", slog.Any("error", errors.WithStack(err)))
		}
		deletedCount++

		if deletedCount%progressStep == 0 {
			progress := min(1, float32(deletedCount)/float32(totalDocuments))
			events <- task.NewEvent(task.WithProgress(0.3*progress), task.WithMessage("deleting old index entries"))
		}

		return nil
	})
	if err != nil {
		return errors.Wrap(err, "could not delete the index entries of the documents")
	}

	slog.InfoContext(ctx, "deleted index entries", "count", deletedCount)

	// Now re-index all documents
	events <- task.NewEvent(task.WithProgress(0.3), task.WithMessage("reindexing documents"))

	indexedCount := 0

	err = WalkDocuments(ctx, h.store, collections, func(doc model.PersistedDocument) error {
		// Re-index the document (documents already have their collections from the store)
		if indexed, err := indexable.Document(doc, h.sourceCode); err != nil {
			slog.ErrorContext(ctx, "could not read document", slog.Any("error", errors.WithStack(err)))
		} else if err := h.index.Index(ctx, indexed); err != nil {
			slog.ErrorContext(ctx, "could not index document", slog.Any("error", errors.WithStack(err)))
		}

		if h.facts != nil {
			if _, err := h.facts.Refresh(ctx, doc); err != nil {
				slog.ErrorContext(ctx, "could not refresh the facts of a document", slog.Any("error", errors.WithStack(err)))
			}
		}
		indexedCount++

		// Update progress (30% to 100%)
		progress := min(1, float32(indexedCount)/float32(totalDocuments))
		events <- task.NewEvent(task.WithProgress(0.3+0.7*progress), task.WithMessage("reindexing"))

		return nil
	})
	if err != nil {
		return errors.Wrap(err, "could not reindex the documents")
	}

	events <- task.NewEvent(task.WithProgress(1), task.WithMessage("reindexing finished"))

	return nil
}

var _ task.Handler = &ReindexHandler{}

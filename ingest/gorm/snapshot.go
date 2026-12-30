package gorm

import (
	"context"
	"database/sql"
	"encoding/gob"
	"encoding/json"
	"io"
	"log/slog"
	"net/url"
	"slices"

	"github.com/bornholm/amoxtli/backup"
	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/model"
	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func init() {
	gob.Register(SnapshottedDocument{})
	gob.Register(SnapshottedCollection{})
	gob.Register(SnapshottedSection{})
}

// GenerateSnapshot implements backup.Snapshotable.
func (s *Store) GenerateSnapshot(ctx context.Context) (io.ReadCloser, error) {
	r, w := io.Pipe()

	go func() {
		defer w.Close()

		encoder := gob.NewEncoder(w)

		if err := s.walkSnapshottedDocuments(ctx, func(d *wrappedDocument) error {
			content, err := d.Content()
			if err != nil {
				return errors.WithStack(err)
			}

			var metadata []byte
			if m := model.Metadata(d); len(m) > 0 {
				if metadata, err = json.Marshal(m); err != nil {
					return errors.WithStack(err)
				}
			}

			return errors.WithStack(encoder.Encode(SnapshottedDocument{
				ID:          string(d.ID()),
				Source:      d.Source().String(),
				ETag:        d.ETag(),
				Content:     content,
				Collections: toSnapshottedCollections(d.Collections()),
				Sections:    toSnapshottedSections(d.Sections()),
				Metadata:    metadata,
			}))
		}); err != nil {
			w.CloseWithError(errors.WithStack(err))
			return
		}
	}()

	return io.NopCloser(r), nil
}

// snapshotPageSize is the number of sources read per query.
const snapshotPageSize = 500

// walkSnapshottedDocuments calls fn on every document, by source. One stored
// during the whole walk is never missed, even when it is saved again meanwhile:
// its ID changes then, but not its source.
//
// The sources are read as they are stored. Those of ingest.WalkDocuments have
// been through url.Parse, and a backup must not rely on both being equal.
func (s *Store) walkSnapshottedDocuments(ctx context.Context, fn func(d *wrappedDocument) error) error {
	var after *string

	for {
		var sources []string

		err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
			query := db.Model(&Document{}).Order("source").Limit(snapshotPageSize)
			if after != nil {
				query = query.Where("source > ?", *after)
			}

			return query.Pluck("source", &sources).Error
		}, sqlite3.LOCKED, sqlite3.BUSY)
		if err != nil {
			return errors.WithStack(err)
		}

		if len(sources) == 0 {
			return nil
		}

		for _, source := range sources {
			if err := ctx.Err(); err != nil {
				return errors.WithStack(err)
			}

			document, err := s.readWholeDocument(ctx, source)
			if errors.Is(err, ingest.ErrNotFound) {
				// Deleted meanwhile.
				continue
			}
			if err != nil {
				return errors.Wrapf(err, "document %q", source)
			}

			if err := fn(document); err != nil {
				return errors.Wrapf(err, "document %q", source)
			}
		}

		after = &sources[len(sources)-1]
	}
}

// readWholeDocument reads a document, its sections and its collections as they
// are at one point in time. They take several queries: without a transaction, a
// document saved again between two of them would come without its sections.
func (s *Store) readWholeDocument(ctx context.Context, source string) (*wrappedDocument, error) {
	var document Document

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		opts := &sql.TxOptions{ReadOnly: true}
		if db.Name() == "postgres" {
			// By default, each query sees what was committed before it. A
			// transaction of SQLite always reads the same state.
			opts.Isolation = sql.LevelRepeatableRead
		}

		document = Document{}

		return db.Transaction(func(tx *gorm.DB) error {
			err := tx.Preload(clause.Associations).First(&document, "source = ?", source).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}

			return errors.WithStack(err)
		}, opts)
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	document.nestSections()

	return &wrappedDocument{&document}, nil
}

// RestoreSnapshot implements backup.Snapshotable.
func (s *Store) RestoreSnapshot(ctx context.Context, r io.Reader) error {
	decoder := gob.NewDecoder(r)

	slog.DebugContext(ctx, "restoring snapshotted documents")
	defer slog.DebugContext(ctx, "snapshotted documents restored")

	batchSize := 100
	batch := make([]model.Document, 0, batchSize)

	for {
		var doc SnapshottedDocument
		if err := decoder.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				if len(batch) > 0 {
					if err := s.SaveDocuments(ctx, batch...); err != nil {
						return errors.WithStack(err)
					}
				}

				return nil
			}

			return errors.WithStack(err)
		}

		batch = append(batch, &snapshottedDocumentWrapper{doc})
		if len(batch) >= batchSize {
			if err := s.SaveDocuments(ctx, batch...); err != nil {
				return errors.WithStack(err)
			}

			batch = nil
		}
	}
}

var _ backup.Snapshotable = &Store{}

type SnapshottedDocument struct {
	ID          string
	Source      string
	ETag        string
	Content     []byte
	Collections []SnapshottedCollection
	Sections    []SnapshottedSection
	// Metadata is the JSON of the document metadata: gob cannot carry the
	// dynamic values of a map[string]any. Absent from the snapshots of
	// earlier versions.
	Metadata []byte
}

type snapshottedDocumentWrapper struct {
	snapshot SnapshottedDocument
}

// ETag implements model.Document.
func (w *snapshottedDocumentWrapper) ETag() string {
	return w.snapshot.ETag
}

// Chunk implements model.Document.
func (w *snapshottedDocumentWrapper) Chunk(start int, end int) ([]byte, error) {
	if start < 0 {
		start = 0
	}

	if end > len(w.snapshot.Content) {
		end = len(w.snapshot.Content)
	}

	if start > end {
		return nil, errors.Errorf("invalid chunk range [%d:%d]", start, end)
	}

	return w.snapshot.Content[start:end], nil
}

// Collections implements model.Document.
func (w *snapshottedDocumentWrapper) Collections() []model.Collection {
	var collections []model.Collection
	for _, c := range w.snapshot.Collections {
		collections = append(collections, &snapshottedCollectionWrapper{c})
	}
	return collections
}

// Metadata implements model.WithMetadata.
func (w *snapshottedDocumentWrapper) Metadata() map[string]any {
	if len(w.snapshot.Metadata) == 0 {
		return nil
	}
	var metadata map[string]any
	if err := json.Unmarshal(w.snapshot.Metadata, &metadata); err != nil {
		return nil
	}
	return metadata
}

// Content implements model.Document.
func (w *snapshottedDocumentWrapper) Content() ([]byte, error) {
	return w.snapshot.Content, nil
}

// ID implements model.Document.
func (w *snapshottedDocumentWrapper) ID() model.DocumentID {
	return model.DocumentID(w.snapshot.ID)
}

// Sections implements model.Document.
func (w *snapshottedDocumentWrapper) Sections() []model.Section {
	var sections []model.Section
	for _, s := range w.snapshot.Sections {
		sections = append(sections, &snapshottedSectionWrapper{
			document: w,
			snapshot: s,
		})
	}
	return sections
}

// Source implements model.Document.
func (w *snapshottedDocumentWrapper) Source() *url.URL {
	source, err := url.Parse(w.snapshot.Source)
	if err != nil {
		panic(errors.WithStack(err))
	}

	return source
}

var _ model.Document = &snapshottedDocumentWrapper{}

type SnapshottedCollection struct {
	ID          string
	Label       string
	Description string
}

type snapshottedCollectionWrapper struct {
	snapshot SnapshottedCollection
}

// Description implements model.Collection.
func (s *snapshottedCollectionWrapper) Description() string {
	return s.snapshot.Description
}

// ID implements model.Collection.
func (s *snapshottedCollectionWrapper) ID() model.CollectionID {
	return model.CollectionID(s.snapshot.ID)
}

// Label implements model.Collection.
func (s *snapshottedCollectionWrapper) Label() string {
	return s.snapshot.Label
}

var _ model.Collection = &snapshottedCollectionWrapper{}

func toSnapshottedCollections(collections []model.Collection) []SnapshottedCollection {
	snapshots := make([]SnapshottedCollection, 0, len(collections))
	for _, c := range collections {
		snapshots = append(snapshots, SnapshottedCollection{
			ID:          string(c.ID()),
			Label:       c.Label(),
			Description: c.Description(),
		})
	}
	return snapshots
}

type SnapshottedSection struct {
	ID       string
	Branch   []string
	Start    int
	End      int
	Level    int
	Sections []SnapshottedSection
}

type snapshottedSectionWrapper struct {
	document model.Document
	parent   model.Section
	snapshot SnapshottedSection
}

// Branch implements model.Section.
func (w *snapshottedSectionWrapper) Branch() []model.SectionID {
	return slices.Collect(func(yield func(model.SectionID) bool) {
		for _, id := range w.snapshot.Branch {
			if !yield(model.SectionID(id)) {
				return
			}
		}
	})
}

// Content implements model.Section.
func (w *snapshottedSectionWrapper) Content() ([]byte, error) {
	return w.Document().Chunk(w.snapshot.Start, w.snapshot.End)
}

// Document implements model.Section.
func (w *snapshottedSectionWrapper) Document() model.Document {
	return w.document
}

// End implements model.Section.
func (w *snapshottedSectionWrapper) End() int {
	return w.snapshot.End
}

// ID implements model.Section.
func (w *snapshottedSectionWrapper) ID() model.SectionID {
	return model.SectionID(w.snapshot.ID)
}

// Level implements model.Section.
func (w *snapshottedSectionWrapper) Level() uint {
	return uint(w.snapshot.Level)
}

// Parent implements model.Section.
func (w *snapshottedSectionWrapper) Parent() model.Section {
	return w.parent
}

// Sections implements model.Section.
func (w *snapshottedSectionWrapper) Sections() []model.Section {
	var sections []model.Section
	for _, s := range w.snapshot.Sections {
		sections = append(sections, &snapshottedSectionWrapper{
			document: w.document,
			parent:   w,
			snapshot: s,
		})
	}
	return sections
}

// Start implements model.Section.
func (w *snapshottedSectionWrapper) Start() int {
	return w.snapshot.Start
}

var _ model.Section = &snapshottedSectionWrapper{}

func toSnapshottedSections(sections []model.Section) []SnapshottedSection {
	snapshots := make([]SnapshottedSection, 0, len(sections))
	for _, s := range sections {
		snapshots = append(snapshots, SnapshottedSection{
			ID: string(s.ID()),
			Branch: slices.Collect(func(yield func(string) bool) {
				for _, id := range s.Branch() {
					if !yield(string(id)) {
						return
					}
				}
			}),
			Start:    s.Start(),
			End:      s.End(),
			Level:    int(s.Level()),
			Sections: toSnapshottedSections(s.Sections()),
		})
	}
	return snapshots
}

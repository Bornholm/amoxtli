package gorm

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/internal/filternorm"
	"github.com/bornholm/amoxtli/model"
	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetDocumentsMetadataBySources implements ingest.MetadataProvider.
func (s *Store) GetDocumentsMetadataBySources(ctx context.Context, sources []string) (map[string]map[string]any, error) {
	result := make(map[string]map[string]any, len(sources))
	if len(sources) == 0 {
		return result, nil
	}

	type row struct {
		Source   string
		Metadata []byte
	}

	var rows []row

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		return db.Model(&Document{}).Select("source, metadata").Where("source IN ?", sources).Scan(&rows).Error
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, r := range rows {
		if len(r.Metadata) == 0 {
			result[r.Source] = nil
			continue
		}
		var metadata map[string]any
		if err := json.Unmarshal(r.Metadata, &metadata); err != nil {
			slog.WarnContext(ctx, "could not unmarshal document metadata", slog.String("source", r.Source), slog.Any("error", errors.WithStack(err)))
			result[r.Source] = nil
			continue
		}
		result[r.Source] = metadata
	}

	return result, nil
}

// ListDocumentDigests implements ingest.Store.
func (s *Store) ListDocumentDigests(ctx context.Context, sourcePrefix string, page int, pageSize int) ([]ingest.DocumentDigest, error) {
	if pageSize <= 0 {
		pageSize = 500
	}

	type row struct {
		ID     string
		Source string
		ETag   string
	}

	var rows []row

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		q := db.Model(&Document{}).Select("id, source, e_tag")
		if sourcePrefix != "" {
			q = q.Where("source LIKE ?", sourcePrefix+"%")
		}
		return q.Order("source").Offset(page * pageSize).Limit(pageSize).Scan(&rows).Error
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	digests := make([]ingest.DocumentDigest, len(rows))
	for i, r := range rows {
		digests[i] = ingest.DocumentDigest{
			ID:     model.DocumentID(r.ID),
			Source: r.Source,
			ETag:   r.ETag,
		}
	}

	return digests, nil
}

// DeleteDocumentByID implements ingest.Store.
func (s *Store) DeleteDocumentByID(ctx context.Context, ids ...model.DocumentID) error {
	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		if err := db.Model(&Section{}).Delete("document_id in ?", ids).Error; err != nil {
			return errors.WithStack(err)
		}

		documentIDs := make([]string, 0, len(ids))
		for _, id := range ids {
			documentIDs = append(documentIDs, string(id))
		}

		// Deleted explicitly rather than left to the foreign key, on the model
		// of the sections above: the cleanup must behave identically whatever
		// the dialect and whatever the state of the constraints.
		if err := deleteBlobReferences(db, documentIDs...); err != nil {
			return errors.WithStack(err)
		}
		if err := deleteFacts(db, documentIDs...); err != nil {
			return errors.WithStack(err)
		}

		if err := db.Model(&Document{}).Delete("id in ?", ids).Error; err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// SectionsExist implements ingest.Store.
func (s *Store) SectionsExist(ctx context.Context, ids []model.SectionID) (map[model.SectionID]bool, error) {
	result := make(map[model.SectionID]bool, len(ids))
	if len(ids) == 0 {
		return result, nil
	}

	strIDs := make([]string, len(ids))
	for i, id := range ids {
		strIDs[i] = string(id)
		result[id] = false
	}

	type sectionIDRow struct {
		ID string `gorm:"column:id"`
	}

	var rows []sectionIDRow

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		return db.Model(&Section{}).Select("id").Where("id IN ?", strIDs).Scan(&rows).Error
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	for _, row := range rows {
		result[model.SectionID(row.ID)] = true
	}

	return result, nil
}

// SectionExists implements ingest.Store.
func (s *Store) SectionExists(ctx context.Context, id model.SectionID) (bool, error) {
	var exists bool

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		var count int64
		if err := db.Model(&Section{}).Where("id = ?", string(id)).Count(&count).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}

			return errors.WithStack(err)
		}

		exists = count > 0

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return false, errors.WithStack(err)
	}

	return exists, nil
}

// GetDocumentByID implements ingest.Store.
func (s *Store) GetDocumentByID(ctx context.Context, id model.DocumentID) (model.PersistedDocument, error) {
	var document Document

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		if err := db.Preload(clause.Associations).First(&document, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}

			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	document.nestSections()

	return &wrappedDocument{&document}, nil
}

// GetCollectionByID implements ingest.Store.
func (s *Store) GetCollectionByID(ctx context.Context, id model.CollectionID, full bool) (model.PersistedCollection, error) {
	var collection Collection

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		query := db
		if full {
			query = query.Preload(clause.Associations)
		}
		if err := query.First(&collection, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}

			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &wrappedCollection{&collection}, nil
}

// GetCollectionStats implements ingest.Store.
func (s *Store) GetCollectionStats(ctx context.Context, id model.CollectionID) (*model.CollectionStats, error) {
	db, err := s.getDatabase(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	languages, err := s.countLanguages(ctx, []model.CollectionID{id})
	if err != nil {
		return nil, errors.WithStack(err)
	}

	stats := &model.CollectionStats{
		TotalDocuments: db.Model(&Collection{ID: string(id)}).Association("Documents").Count(),
		Languages:      languages,
	}

	return stats, nil
}

// ListCollectionLanguages implements pipeline.CollectionLanguageLister: the
// languages of the given collections (all of them when ids is empty), ordered
// by decreasing number of documents.
func (s *Store) ListCollectionLanguages(ctx context.Context, ids []model.CollectionID) ([]string, error) {
	languages, err := s.countLanguages(ctx, ids)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	codes := slices.Collect(maps.Keys(languages))

	slices.SortFunc(codes, func(a, b string) int {
		if languages[a] != languages[b] {
			return cmp.Compare(languages[b], languages[a])
		}

		return cmp.Compare(a, b)
	})

	return codes, nil
}

// metadataQuery selects the ID and the metadata of the documents of the given
// collections, or of the whole corpus when ids is empty.
func metadataQuery(db *gorm.DB, ids []model.CollectionID) *gorm.DB {
	query := db.Model(&Document{}).
		Select("documents.id, documents.metadata").
		Where("documents.metadata IS NOT NULL")

	if len(ids) == 0 {
		return query
	}

	collectionIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		collectionIDs = append(collectionIDs, string(id))
	}

	return query.
		Joins("JOIN documents_collections ON documents_collections.document_id = documents.id").
		Where("documents_collections.collection_id IN ?", collectionIDs)
}

// countLanguages counts the documents per detected natural language over the
// given collections, or over the whole corpus when ids is empty.
//
// The tally is computed in Go over the metadata blobs rather than pushed down
// as a JSON aggregate, which would tie the store to one SQL dialect. Only the
// metadata column is read — a short JSON header, never the document content,
// which on SQLite takes an index (see indexMetadata).
func (s *Store) countLanguages(ctx context.Context, ids []model.CollectionID) (map[string]int64, error) {
	// The document id comes along so a document belonging to several of the
	// listed collections — which the join yields once per collection — is only
	// counted once. Deduplicating in Go keeps the query free of the DISTINCT /
	// GROUP BY rules that differ between SQLite and PostgreSQL.
	type row struct {
		ID       string
		Metadata []byte
	}

	var rows []row

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		return metadataQuery(db, ids).Scan(&rows).Error
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	languages := map[string]int64{}
	counted := make(map[string]struct{}, len(rows))

	for _, r := range rows {
		if len(r.Metadata) == 0 {
			continue
		}

		if _, seen := counted[r.ID]; seen {
			continue
		}
		counted[r.ID] = struct{}{}

		var metadata map[string]any

		if err := json.Unmarshal(r.Metadata, &metadata); err != nil {
			slog.WarnContext(ctx, "could not unmarshal document metadata", slog.String("document", r.ID), slog.Any("error", errors.WithStack(err)))
			continue
		}

		code, ok := metadata[ingest.MetadataKeyLang].(string)
		if !ok || code == "" {
			continue
		}

		languages[code]++
	}

	return languages, nil
}

// CreateCollection implements ingest.Store.
func (s *Store) CreateCollection(ctx context.Context, label string) (model.PersistedCollection, error) {
	var collection model.PersistedCollection
	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		coll := Collection{
			ID:    string(model.NewCollectionID()),
			Label: label,
		}

		if err := db.Create(&coll).Error; err != nil {
			return errors.WithStack(err)
		}

		collection = &wrappedCollection{&coll}

		return nil
	}, sqlite3.BUSY, sqlite3.LOCKED)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return collection, nil
}

// UpdateCollection implements ingest.Store.
func (s *Store) UpdateCollection(ctx context.Context, id model.CollectionID, updates ingest.CollectionUpdates) (model.PersistedCollection, error) {
	var collection Collection

	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		// First, find the existing collection
		if err := db.First(&collection, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}
			return errors.WithStack(err)
		}

		// Prepare updates map
		updateFields := make(map[string]interface{})

		if updates.Label != nil {
			updateFields["label"] = *updates.Label
		}

		if updates.Description != nil {
			updateFields["description"] = *updates.Description
		}

		// Only perform update if there are fields to update
		if len(updateFields) > 0 {
			if err := db.Model(&collection).Updates(updateFields).Error; err != nil {
				return errors.WithStack(err)
			}
		}

		// Reload the collection to get the updated values
		if err := db.Preload(clause.Associations).First(&collection, "id = ?", id).Error; err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &wrappedCollection{&collection}, nil
}

// DeleteCollection implements ingest.Store.
func (s *Store) DeleteCollection(ctx context.Context, id model.CollectionID) error {
	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		if err := db.Model(&Collection{}).Delete("id = ?", id).Error; err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// QueryCollections implements ingest.Store.
func (s *Store) QueryCollections(ctx context.Context, opts ingest.QueryCollectionsOptions) ([]model.PersistedCollection, error) {
	db, err := s.getDatabase(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	query := db.Model(&Collection{})

	if len(opts.IDs) > 0 {
		rawCollectionIDs := slices.Collect(func(yield func(string) bool) {
			for _, id := range opts.IDs {
				if !yield(string(id)) {
					return
				}
			}
		})
		query = query.Where("id in ?", rawCollectionIDs)
	}

	if opts.Page != nil {
		limit := 100
		if opts.Limit != nil {
			limit = *opts.Limit
		}

		query = query.Offset(*opts.Page * limit)
	}

	if opts.Limit != nil {
		query = query.Limit(*opts.Limit)
	}

	if !opts.HeaderOnly {
		query = query.Preload(clause.Associations)
	}

	var collections []*Collection

	if err := query.Find(&collections).Error; err != nil {
		return nil, errors.WithStack(err)
	}

	wrappedCollections := make([]model.PersistedCollection, 0, len(collections))
	for _, c := range collections {
		wrappedCollections = append(wrappedCollections, &wrappedCollection{c})
	}

	return wrappedCollections, nil
}

// ListCollections implements pipeline.CollectionLister.
func (s *Store) ListCollections(ctx context.Context, ids []model.CollectionID) ([]model.Collection, error) {
	persisted, err := s.QueryCollections(ctx, ingest.QueryCollectionsOptions{
		IDs:        ids,
		HeaderOnly: true,
	})
	if err != nil {
		return nil, errors.WithStack(err)
	}

	collections := make([]model.Collection, 0, len(persisted))
	for _, c := range persisted {
		collections = append(collections, c)
	}

	return collections, nil
}

// GetSectionByID implements ingest.Store.
func (s *Store) GetSectionByID(ctx context.Context, id model.SectionID) (model.Section, error) {
	var section Section

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		if err := db.Model(&section).Preload(clause.Associations).First(&section, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}

			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &wrappedSection{s: &section, d: section.Document}, nil
}

// GetSectionsByIDs implements ingest.Store.
func (s *Store) GetSectionsByIDs(ctx context.Context, ids []model.SectionID) (map[model.SectionID]model.Section, error) {
	if len(ids) == 0 {
		return make(map[model.SectionID]model.Section), nil
	}

	var sections []Section

	rawIDs := make([]string, len(ids))
	for i, id := range ids {
		rawIDs[i] = string(id)
	}

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		if err := db.Preload(clause.Associations).Find(&sections, "id in ?", rawIDs).Error; err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	result := make(map[model.SectionID]model.Section, len(sections))
	for i := range sections {
		result[model.SectionID(sections[i].ID)] = &wrappedSection{s: &sections[i], d: sections[i].Document}
	}

	return result, nil
}

// DeleteDocumentBySource implements ingest.Store.
func (s *Store) DeleteDocumentBySource(ctx context.Context, source *url.URL) error {
	if source == nil {
		return errors.WithStack(ErrMissingSource)
	}

	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		var doc Document
		if err := db.First(&doc, "source = ?", source.String()).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}

			return errors.WithStack(err)
		}

		if err := deleteFacts(db, doc.ID); err != nil {
			return errors.WithStack(err)
		}

		if err := db.Select(clause.Associations).Delete(&doc).Error; err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// QueryDocuments implements ingest.Store.
func (s *Store) QueryDocuments(ctx context.Context, opts ingest.QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
	var (
		documents []*Document
		total     int64
	)

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		limit := 10
		if opts.Limit != nil {
			limit = *opts.Limit
		}

		page := 0
		if opts.Page != nil {
			page = *opts.Page
		}

		if err := filterDocuments(db.Model(&Document{}), opts).Count(&total).Error; err != nil {
			return errors.WithStack(err)
		}

		order := "source"
		if opts.SortBy != nil || opts.SortOrder != nil {
			order = documentOrder(opts)
		}

		query := db.Order(order).Limit(limit).Offset(page * limit)

		if opts.AfterSource != nil {
			query = query.Where("source > ?", *opts.AfterSource)
		}

		if !opts.HeaderOnly {
			query = query.Preload(clause.Associations)
		} else {
			// Metadata belongs to the header: it is a short JSON blob, unlike
			// Content, and callers listing documents need it to know which keys
			// are available for filtering.
			query = query.Omit(clause.Associations).Select("ID", "CreatedAt", "UpdatedAt", "Source", "ETag", "Metadata")
		}

		if err := filterDocuments(query, opts).Find(&documents).Error; err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.BUSY, sqlite3.LOCKED)
	if err != nil {
		return nil, total, errors.WithStack(err)
	}

	wrappedDocuments := make([]model.PersistedDocument, 0, len(documents))
	for _, d := range documents {
		d.nestSections()
		wrappedDocuments = append(wrappedDocuments, &wrappedDocument{d})
	}

	return wrappedDocuments, total, nil
}

// filterDocuments applies every filter of opts. A deletion selects its documents
// with them: one left out would delete more than what was asked.
func filterDocuments(query *gorm.DB, opts ingest.QueryDocumentsOptions) *gorm.DB {
	if opts.MatchingSource != nil {
		query = query.Where("source = ?", opts.MatchingSource.String())
	}

	if opts.SourcePattern != nil && *opts.SourcePattern != "" {
		query = query.Where("source LIKE ?", "%"+*opts.SourcePattern+"%")
	}

	if opts.Orphaned != nil {
		if *opts.Orphaned {
			// Find documents that have no collections attached
			query = query.Where("id NOT IN (SELECT document_id FROM documents_collections)")
		} else {
			// Find documents that have at least one collection attached
			query = query.Where("id IN (SELECT document_id FROM documents_collections)")
		}
	}

	return query
}

// SaveDocuments implements ingest.Store. The whole batch is written in a
// single transaction: one commit — and, on SQLite, one WAL sync — instead of
// one per document.
func (s *Store) SaveDocuments(ctx context.Context, documents ...model.Document) error {
	if len(documents) == 0 {
		return nil
	}

	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		for _, doc := range documents {
			if _, err := replaceDocument(db, doc); err != nil {
				return errors.WithStack(err)
			}
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// replaceDocument replaces the document with the same source, within the
// transaction of the caller, and returns its identifier.
func replaceDocument(db *gorm.DB, doc model.Document) (string, error) {
	var createSection func(s *Section) error
	createSection = func(s *Section) error {
		err := db.
			Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "id"}},
				UpdateAll: true,
			}).
			Omit("Sections", "Parent", "Document").Create(s).Error
		if err != nil {
			return errors.WithStack(err)
		}

		for _, ss := range s.Sections {
			if err := createSection(ss); err != nil {
				return errors.WithStack(err)
			}

			err := db.Model(&Section{}).
				Where("id = ?", ss.ID).
				Updates(map[string]any{
					"parent_id":   s.ID,
					"document_id": s.DocumentID,
				}).
				Error
			if err != nil {
				return errors.WithStack(err)
			}
		}

		return nil
	}

	source := doc.Source()
	if source == nil {
		return "", errors.WithStack(ErrMissingSource)
	}

	var existing Document
	if err := db.First(&existing, "source = ?", source.String()).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", errors.WithStack(err)
	}

	if existing.ID != "" {
		// Re-indexing replaces the document: its previous references
		// must go with it, or the blob garbage collector would keep
		// images the new content no longer mentions.
		if err := deleteBlobReferences(db, existing.ID); err != nil {
			return "", errors.WithStack(err)
		}
		if err := deleteFacts(db, existing.ID); err != nil {
			return "", errors.WithStack(err)
		}

		if err := db.Delete(&existing).Error; err != nil {
			return "", errors.WithStack(err)
		}
	}

	document, err := fromDocument(doc)
	if err != nil {
		return "", errors.WithStack(err)
	}

	if res := db.Omit("Sections").Create(document); res.Error != nil {
		return "", errors.WithStack(res.Error)
	}

	// Same transaction as the document itself: the derived index can
	// never survive a write that was rolled back, nor miss one that
	// committed.
	if err := saveBlobReferences(db, document); err != nil {
		return "", errors.WithStack(err)
	}

	for _, s := range document.Sections {
		if err := createSection(s); err != nil {
			return "", errors.WithStack(err)
		}
	}

	return document.ID, nil
}

// QueryDocumentsByCollectionID implements ingest.Store.
func (s *Store) QueryDocumentsByCollectionID(ctx context.Context, collectionID model.CollectionID, opts ingest.QueryDocumentsOptions) ([]model.PersistedDocument, int64, error) {
	var (
		documents []*Document
		total     int64
	)

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		limit := 10
		if opts.Limit != nil {
			limit = *opts.Limit
		}

		page := 0
		if opts.Page != nil {
			page = *opts.Page
		}

		// Query documents that belong to the specified collection
		// using the many-to-many join table
		query := db.Model(&Document{}).Where(
			"id IN (SELECT document_id FROM documents_collections WHERE collection_id = ?)",
			string(collectionID),
		)

		// Before the count, so that the total reflects the filters.
		query = filterDocuments(query, opts)

		if err := query.Count(&total).Error; err != nil {
			return errors.WithStack(err)
		}

		if opts.AfterSource != nil {
			query = query.Where("source > ?", *opts.AfterSource)
		}

		query = query.Limit(limit).Offset(page * limit).Order(documentOrder(opts))

		if !opts.HeaderOnly {
			query = query.Preload(clause.Associations)
		} else {
			// Metadata belongs to the header: it is a short JSON blob, unlike
			// Content, and callers listing documents need it to know which keys
			// are available for filtering.
			query = query.Omit(clause.Associations).Select("ID", "CreatedAt", "UpdatedAt", "Source", "ETag", "Metadata")
		}

		if err := query.Find(&documents).Error; err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.BUSY, sqlite3.LOCKED)
	if err != nil {
		return nil, total, errors.WithStack(err)
	}

	wrappedDocuments := make([]model.PersistedDocument, 0, len(documents))
	for _, d := range documents {
		d.nestSections()
		wrappedDocuments = append(wrappedDocuments, &wrappedDocument{d})
	}

	return wrappedDocuments, total, nil
}

// documentOrder returns the ORDER BY of opts, built from known columns only to
// prevent SQL injection.
func documentOrder(opts ingest.QueryDocumentsOptions) string {
	if opts.AfterSource != nil {
		return "source"
	}

	direction := "DESC"
	if opts.SortOrder != nil && strings.ToLower(*opts.SortOrder) == "asc" {
		direction = "ASC"
	}

	if opts.SortBy != nil && *opts.SortBy == "source" {
		return "source " + direction
	}

	// Documents saved together may share their date.
	return "created_at " + direction + ", source"
}

// UpdateDocumentMetadata implements ingest.DocumentUpdater.
func (s *Store) UpdateDocumentMetadata(ctx context.Context, id model.DocumentID, metadata map[string]any) error {
	var encoded []byte

	// Canonicalized like on save, so filters see the same values whatever the
	// write path.
	if m := filternorm.Metadata(metadata); len(m) > 0 {
		var err error
		if encoded, err = json.Marshal(m); err != nil {
			return errors.WithStack(err)
		}
	}

	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		res := db.Model(&Document{}).Where("id = ?", string(id)).Update("metadata", encoded)
		if res.Error != nil {
			return errors.WithStack(res.Error)
		}
		if res.RowsAffected == 0 {
			return errors.WithStack(ingest.ErrNotFound)
		}
		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)

	return errors.WithStack(err)
}

// SetDocumentCollections implements ingest.DocumentUpdater.
func (s *Store) SetDocumentCollections(ctx context.Context, id model.DocumentID, collections []model.CollectionID) error {
	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		document := &Document{ID: string(id)}
		if err := db.Select("id").First(document).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}
			return errors.WithStack(err)
		}

		targets := make([]*Collection, 0, len(collections))
		if len(collections) > 0 {
			ids := make([]string, 0, len(collections))
			for _, c := range collections {
				ids = append(ids, string(c))
			}
			if err := db.Where("id IN ?", ids).Find(&targets).Error; err != nil {
				return errors.WithStack(err)
			}
			if len(targets) != len(ids) {
				return errors.Wrap(ingest.ErrNotFound, "unknown collection")
			}
		}

		if err := db.Model(document).Association("Collections").Replace(targets); err != nil {
			return errors.WithStack(err)
		}

		return nil
	}, sqlite3.LOCKED, sqlite3.BUSY)

	return errors.WithStack(err)
}

var _ ingest.DocumentUpdater = &Store{}

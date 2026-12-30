package ingest

import (
	"context"
	"net/url"

	"github.com/bornholm/amoxtli/model"
)

// DocumentDigest holds a minimal projection of a document used for bulk change detection.
type DocumentDigest struct {
	ID     model.DocumentID
	Source string
	ETag   string
}

// Store persists documents, sections and collections backing the ingestion pipeline.
type Store interface {
	// ListDocumentDigests returns (Source, ETag) pairs for documents whose source URL
	// starts with sourcePrefix, in the order of the sources. Results are paginated;
	// pageSize=0 defaults to 500.
	ListDocumentDigests(ctx context.Context, sourcePrefix string, page int, pageSize int) ([]DocumentDigest, error)

	// GetDocumentByID returns a document with the tree of its sections. So do the
	// queries below, unless they are asked for the headers only.
	GetDocumentByID(ctx context.Context, id model.DocumentID) (model.PersistedDocument, error)
	SaveDocuments(ctx context.Context, documents ...model.Document) error
	DeleteDocumentBySource(ctx context.Context, source *url.URL) error
	DeleteDocumentByID(ctx context.Context, ids ...model.DocumentID) error

	// QueryDocuments returns a page of the documents, in the order of their sources
	// unless opts asks for another.
	// Pages numbered with Page shift when documents are added or removed: read all
	// the documents with WalkDocuments or WalkDocumentHeaders.
	QueryDocuments(ctx context.Context, opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error)

	// QueryDocumentsByCollectionID retrieves all documents belonging to a specific collection.
	QueryDocumentsByCollectionID(ctx context.Context, collectionID model.CollectionID, opts QueryDocumentsOptions) ([]model.PersistedDocument, int64, error)

	// GetSectionByID and GetSectionsByIDs return the sections with their direct
	// subsections only: use GetDocumentByID for the whole tree.
	GetSectionByID(ctx context.Context, id model.SectionID) (model.Section, error)
	GetSectionsByIDs(ctx context.Context, ids []model.SectionID) (map[model.SectionID]model.Section, error)
	SectionExists(ctx context.Context, id model.SectionID) (bool, error)
	// SectionsExist checks the existence of multiple sections in a single query.
	SectionsExist(ctx context.Context, ids []model.SectionID) (map[model.SectionID]bool, error)

	GetCollectionByID(ctx context.Context, id model.CollectionID, full bool) (model.PersistedCollection, error)
	QueryCollections(ctx context.Context, opts QueryCollectionsOptions) ([]model.PersistedCollection, error)
	CreateCollection(ctx context.Context, label string) (model.PersistedCollection, error)
	UpdateCollection(ctx context.Context, id model.CollectionID, updates CollectionUpdates) (model.PersistedCollection, error)
	GetCollectionStats(ctx context.Context, id model.CollectionID) (*model.CollectionStats, error)
	DeleteCollection(ctx context.Context, id model.CollectionID) error
}

// MetadataProvider is an optional capability a Store may implement to expose
// document metadata keyed by source URL. The ingestion Manager uses it to apply
// metadata filters at search time. A Store that does not implement it cannot be
// used together with a search metadata filter.
type MetadataProvider interface {
	// GetDocumentsMetadataBySources returns, for each of the given source URLs
	// that maps to a stored document, the document's metadata. Sources without
	// a document (or without metadata) may be omitted from the result.
	GetDocumentsMetadataBySources(ctx context.Context, sources []string) (map[string]map[string]any, error)
}

type QueryDocumentsOptions struct {
	// Page is the 0-based page index: the query skips Page*Limit documents.
	Page  *int
	Limit *int

	// AfterSource reads the documents page by page without an offset: only those
	// whose source comes after this one, in the order of the sources, whatever
	// SortBy and SortOrder. The source is what a document keeps when it is saved
	// again; its ID and its dates change.
	AfterSource *string

	// Do not retrieve associations
	HeaderOnly bool

	// Filters: a document has to match all of them, and the total returned with
	// the page only counts those that do

	// Documents matching the given source
	MatchingSource *url.URL

	// Documents without parent collection
	Orphaned *bool

	// Documents matching the given source pattern (LIKE %pattern%)
	SourcePattern *string

	// Column to sort by: "source" or "created_at" (default). QueryDocuments sorts
	// by ascending source when neither this nor SortOrder is given.
	SortBy *string

	// Sort direction: "asc" or "desc" (default)
	SortOrder *string
}

type QueryCollectionsOptions struct {
	Page  *int
	Limit *int

	// Do not retrieve associations
	HeaderOnly bool

	// Filters

	// Collections with these ids
	IDs []model.CollectionID
}

type CollectionUpdates struct {
	Label       *string
	Description *string
}

// DocumentUpdater is an optional capability of a Store able to change a
// document's metadata and collections in place, without saving it again.
type DocumentUpdater interface {
	// UpdateDocumentMetadata replaces the metadata of a document.
	UpdateDocumentMetadata(ctx context.Context, id model.DocumentID, metadata map[string]any) error
	// SetDocumentCollections replaces the collections a document belongs to.
	SetDocumentCollections(ctx context.Context, id model.DocumentID, collections []model.CollectionID) error
}

// BlobReferrerLister is an optional capability of a Store able to tell which
// documents reference a blob — to check that an image is reachable through a
// document a user may read, typically.
type BlobReferrerLister interface {
	// DocumentsReferencingBlob returns the IDs of the documents whose content
	// references the blob.
	DocumentsReferencingBlob(ctx context.Context, hash string) ([]model.DocumentID, error)
}

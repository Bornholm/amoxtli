package gorm

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

// ErrClearFacts is returned when facts are used with an encrypted store that
// was not allowed to keep them in clear, see WithClearFacts.
var ErrClearFacts = errors.New("facts are stored in clear, which an encrypted store must be told to accept")

// WithClearFacts allows a store encrypting its documents (WithEncryptionKey) to
// keep their facts. Facts are read from the content of the documents, yet they
// are stored in clear: queries select them.
func WithClearFacts() StoreOptionFunc {
	return func(s *Store) {
		s.clearFacts = true
	}
}

// DocumentFact is a fact stated by a document. It is derived from the document
// and disappears with it.
type DocumentFact struct {
	ID         uint   `gorm:"primaryKey"`
	DocumentID string `gorm:"not null;size:64;index"`
	Relation   string `gorm:"not null;index:idx_document_facts_subject,priority:1;index:idx_document_facts_object,priority:1"`

	SubjectID    string `gorm:"not null;index:idx_document_facts_subject,priority:2"`
	SubjectType  string `gorm:"not null"`
	SubjectLabel string

	// ObjectID and ObjectType are empty for a literal, ObjectValue is its text
	// or the label of the entity.
	ObjectID    string `gorm:"index:idx_document_facts_object,priority:2"`
	ObjectType  string
	ObjectKind  string `gorm:"not null"`
	ObjectValue string

	// Dates are kept as ISO 8601 texts, which tell their precision.
	ValidFrom  string
	ValidTo    string
	Ongoing    bool
	ObservedAt string

	SectionID   string
	StartOffset int
	EndOffset   int

	Document *Document `gorm:"foreignKey:DocumentID;constraint:OnDelete:CASCADE"`
}

// TableName pins the table name so it does not depend on gorm's pluralization.
func (DocumentFact) TableName() string {
	return "document_facts"
}

// factsBatchSize bounds the variables of an insertion.
const factsBatchSize = 200

// CheckFacts reports whether the store may keep facts.
func (s *Store) CheckFacts() error {
	if s.cipher != nil && !s.clearFacts {
		return errors.WithStack(ErrClearFacts)
	}
	return nil
}

// SaveFacts implements ontology.Store.
func (s *Store) SaveFacts(ctx context.Context, source *url.URL, facts []ontology.Fact) error {
	if source == nil {
		return errors.WithStack(ErrMissingSource)
	}
	if err := s.CheckFacts(); err != nil {
		return err
	}

	rows, err := factRows(source, facts)
	if err != nil {
		return err
	}

	err = s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		var document Document
		if err := db.Select("id").First(&document, "source = ?", source.String()).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(ingest.ErrNotFound)
			}
			return errors.WithStack(err)
		}

		if err := deleteFacts(db, document.ID); err != nil {
			return errors.WithStack(err)
		}

		return insertFacts(db, document.ID, rows)
	}, sqlite3.LOCKED, sqlite3.BUSY)

	return errors.WithStack(err)
}

// SaveDocument implements ontology.Store.
func (s *Store) SaveDocument(ctx context.Context, doc model.Document, facts []ontology.Fact) error {
	source := doc.Source()
	if source == nil {
		return errors.WithStack(ErrMissingSource)
	}
	if err := s.CheckFacts(); err != nil {
		return err
	}

	rows, err := factRows(source, facts)
	if err != nil {
		return err
	}

	err = s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		id, err := replaceDocument(db, doc)
		if err != nil {
			return errors.WithStack(err)
		}

		return insertFacts(db, id, rows)
	}, sqlite3.LOCKED, sqlite3.BUSY)

	return errors.WithStack(err)
}

func factRows(source *url.URL, facts []ontology.Fact) ([]DocumentFact, error) {
	rows := make([]DocumentFact, len(facts))
	for i, fact := range facts {
		rows[i] = fromFact(fact)
		// A fact that cannot be read back would fail every later query.
		if _, err := rows[i].fact(source); err != nil {
			return nil, errors.Wrapf(err, "could not store a fact of relation %q", fact.Relation)
		}
	}
	return rows, nil
}

// insertFacts adds the facts of a document that has none.
func insertFacts(db *gorm.DB, documentID string, rows []DocumentFact) error {
	if len(rows) == 0 {
		return nil
	}

	for i := range rows {
		// Reset too: a retried transaction would insert the identifiers of the
		// one rolled back.
		rows[i].ID, rows[i].DocumentID = 0, documentID
	}

	return errors.WithStack(db.Omit("Document").CreateInBatches(&rows, factsBatchSize).Error)
}

// deleteFacts drops the facts of the given documents.
func deleteFacts(db *gorm.DB, documentIDs ...string) error {
	if len(documentIDs) == 0 {
		return nil
	}
	return errors.WithStack(db.Where("document_id IN ?", documentIDs).Delete(&DocumentFact{}).Error)
}

// ListFacts implements ontology.Store.
func (s *Store) ListFacts(ctx context.Context, selection ontology.Selection) ([]ontology.Fact, error) {
	if err := s.CheckFacts(); err != nil {
		return nil, err
	}

	var rows []struct {
		DocumentFact
		Source string
	}

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		query := db.WithContext(ctx).Table("document_facts").
			Select("document_facts.*, documents.source").
			Joins("JOIN documents ON documents.id = document_facts.document_id")

		if len(selection.Relations) > 0 {
			query = query.Where("document_facts.relation IN ?", selection.Relations)
		}
		if len(selection.Subjects) > 0 {
			query = query.Where("document_facts.subject_id IN ?", selection.Subjects)
		}
		if len(selection.Objects) > 0 {
			query = query.Where("document_facts.object_id IN ?", selection.Objects)
		}
		if len(selection.Collections) > 0 {
			query = query.Where("document_facts.document_id IN (SELECT document_id FROM documents_collections WHERE collection_id IN ?)", selection.Collections)
		}

		// A retry must not append to the rows of the failed attempt.
		rows = nil

		return errors.WithStack(query.Order("document_facts.id").Scan(&rows).Error)
	}, sqlite3.LOCKED, sqlite3.BUSY)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	sources := map[string]*url.URL{}
	facts := make([]ontology.Fact, len(rows))

	for i, row := range rows {
		source, exists := sources[row.Source]
		if !exists {
			if source, err = url.Parse(row.Source); err != nil {
				return nil, errors.WithStack(err)
			}
			sources[row.Source] = source
		}
		if facts[i], err = row.fact(source); err != nil {
			return nil, errors.Wrapf(err, "could not read fact %d", row.ID)
		}
	}

	return facts, nil
}

func fromFact(fact ontology.Fact) DocumentFact {
	row := DocumentFact{
		Relation:     fact.Relation,
		SubjectID:    storable(fact.Subject.ID),
		SubjectType:  fact.Subject.Type,
		SubjectLabel: storable(fact.Subject.Label),
		ObjectKind:   string(fact.Object.Kind()),
		ObjectValue:  storable(fact.Object.String()),
		ValidFrom:    fact.Valid.From.String(),
		ValidTo:      fact.Valid.To.String(),
		Ongoing:      fact.Valid.Ongoing,
		ObservedAt:   fact.ObservedAt.String(),
		SectionID:    string(fact.Evidence.Section),
		StartOffset:  fact.Evidence.Start,
		EndOffset:    fact.Evidence.End,
	}

	if ref, ok := fact.Object.(ontology.EntityRef); ok {
		row.ObjectID, row.ObjectType, row.ObjectValue = storable(ref.ID), ref.Type, storable(ref.Label)
	}

	return row
}

// storable removes what PostgreSQL refuses in a text.
func storable(text string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", "")
}

func (f DocumentFact) fact(source *url.URL) (ontology.Fact, error) {
	fact := ontology.Fact{
		Subject:  ontology.EntityRef{Type: f.SubjectType, ID: f.SubjectID, Label: f.SubjectLabel},
		Relation: f.Relation,
		Valid:    ontology.Period{Ongoing: f.Ongoing},
		Evidence: ontology.Evidence{Source: source, Section: model.SectionID(f.SectionID), Start: f.StartOffset, End: f.EndOffset},
	}

	for _, date := range []struct {
		text string
		read *ontology.Date
	}{{f.ValidFrom, &fact.Valid.From}, {f.ValidTo, &fact.Valid.To}, {f.ObservedAt, &fact.ObservedAt}} {
		if date.text == "" {
			continue
		}
		var err error
		if *date.read, err = ontology.ParseDate(date.text); err != nil {
			return ontology.Fact{}, errors.WithStack(err)
		}
	}

	switch ontology.Kind(f.ObjectKind) {
	case ontology.KindEntity:
		fact.Object = ontology.EntityRef{Type: f.ObjectType, ID: f.ObjectID, Label: f.ObjectValue}
	case ontology.KindText:
		fact.Object = ontology.Text(f.ObjectValue)
	case ontology.KindNumber:
		number, err := strconv.ParseFloat(f.ObjectValue, 64)
		if err != nil {
			return ontology.Fact{}, errors.WithStack(err)
		}
		fact.Object = ontology.Number(number)
	case ontology.KindBool:
		fact.Object = ontology.Bool(f.ObjectValue == "true")
	case ontology.KindDate:
		date, err := ontology.ParseDate(f.ObjectValue)
		if err != nil {
			return ontology.Fact{}, errors.WithStack(err)
		}
		fact.Object = date
	default:
		return ontology.Fact{}, errors.Errorf("unknown kind %q", f.ObjectKind)
	}

	return fact, nil
}

var _ ontology.Store = &Store{}

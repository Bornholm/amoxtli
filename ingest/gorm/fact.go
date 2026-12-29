package gorm

import (
	"context"
	"log/slog"
	"net/url"
	"strconv"
	"strings"

	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/ncruces/go-sqlite3"
	"github.com/pkg/errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

// FactEntity is an entity named by the facts of a document. Its name, often long
// and repeated, is kept once per document rather than in each fact: it takes
// little room and disappears with the document, whatever the others name.
type FactEntity struct {
	ID         uint   `gorm:"primaryKey"`
	DocumentID string `gorm:"not null;size:64;index"`
	Key        string `gorm:"not null;index"`
	Type       string `gorm:"not null"`
	// Label is null when it is the key.
	Label *string

	Document *Document `gorm:"foreignKey:DocumentID;constraint:OnDelete:CASCADE"`
}

// TableName pins the table name so it does not depend on gorm's pluralization.
func (FactEntity) TableName() string {
	return "fact_entities"
}

// DocumentFact is a fact stated by a document, that of its subject. It is
// derived from the document and disappears with it.
type DocumentFact struct {
	ID        uint   `gorm:"primaryKey"`
	Relation  string `gorm:"not null;index:idx_document_facts_subject,priority:1;index:idx_document_facts_object,priority:1"`
	SubjectID uint   `gorm:"not null;index;index:idx_document_facts_subject,priority:2"`

	// ObjectID is null for a literal, ObjectValue is its text.
	ObjectID    *uint  `gorm:"index:idx_document_facts_object,priority:2"`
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

	Subject *FactEntity `gorm:"foreignKey:SubjectID;constraint:OnDelete:CASCADE"`
	// Without a constraint, which would need an index of its own: the object
	// belongs to the document of the subject, and disappears with it.
	Object *FactEntity `gorm:"foreignKey:ObjectID;constraint:-"`
}

// TableName pins the table name so it does not depend on gorm's pluralization.
func (DocumentFact) TableName() string {
	return "document_facts"
}

// dropFormerFacts drops the facts of the first layout, never released, which
// repeated the names in each fact. They are derived from the documents.
func dropFormerFacts(db *gorm.DB) error {
	migrator := db.Migrator()
	if !migrator.HasTable(&DocumentFact{}) || !migrator.HasColumn(&DocumentFact{}, "subject_label") {
		return nil
	}

	slog.Warn("the facts were stored in a former layout and are dropped: run `amoxtli facts rebuild`, or call Codex.RebuildFacts")

	return errors.WithStack(migrator.DropTable(&DocumentFact{}))
}

// factRow is a fact with the names of its entities.
type factRow struct {
	DocumentFact

	SubjectKey   string
	SubjectType  string
	SubjectLabel string
	ObjectKey    string
	ObjectType   string
	ObjectLabel  string

	Source string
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

func factRows(source *url.URL, facts []ontology.Fact) ([]factRow, error) {
	rows := make([]factRow, len(facts))
	for i, fact := range facts {
		rows[i] = fromFact(fact)
		// A fact that cannot be read back would fail every later query.
		if _, err := rows[i].fact(source); err != nil {
			return nil, errors.Wrapf(err, "could not store a fact of relation %q", fact.Relation)
		}
	}
	return rows, nil
}

// insertFacts adds the facts of a document that has none. It leaves the rows
// untouched: a transaction may be retried.
func insertFacts(db *gorm.DB, documentID string, rows []factRow) error {
	if len(rows) == 0 {
		return nil
	}

	type name struct{ key, typeName, label string }

	var entities []*FactEntity
	known := map[name]*FactEntity{}
	entity := func(key, typeName, label string) *FactEntity {
		n := name{key, typeName, label}
		if known[n] == nil {
			known[n] = &FactEntity{DocumentID: documentID, Key: key, Type: typeName}
			if label != key {
				known[n].Label = &label
			}
			entities = append(entities, known[n])
		}
		return known[n]
	}

	facts := make([]DocumentFact, len(rows))
	for i, row := range rows {
		facts[i] = row.DocumentFact
		facts[i].Subject = entity(row.SubjectKey, row.SubjectType, row.SubjectLabel)
		if row.ObjectKind == string(ontology.KindEntity) {
			facts[i].Object = entity(row.ObjectKey, row.ObjectType, row.ObjectLabel)
		}
	}

	if err := db.Omit(clause.Associations).CreateInBatches(&entities, factsBatchSize).Error; err != nil {
		return errors.WithStack(err)
	}

	for i := range facts {
		facts[i].SubjectID = facts[i].Subject.ID
		if facts[i].Object != nil {
			facts[i].ObjectID = &facts[i].Object.ID
		}
	}

	return errors.WithStack(db.Omit(clause.Associations).CreateInBatches(&facts, factsBatchSize).Error)
}

// deleteFacts drops the facts of the given documents.
func deleteFacts(db *gorm.DB, documentIDs ...string) error {
	if len(documentIDs) == 0 {
		return nil
	}

	entities := db.Model(&FactEntity{}).Select("id").Where("document_id IN ?", documentIDs)
	if err := db.Where("subject_id IN (?)", entities).Delete(&DocumentFact{}).Error; err != nil {
		return errors.WithStack(err)
	}

	return errors.WithStack(db.Where("document_id IN ?", documentIDs).Delete(&FactEntity{}).Error)
}

// ListFacts implements ontology.Store.
func (s *Store) ListFacts(ctx context.Context, selection ontology.Selection) ([]ontology.Fact, error) {
	if err := s.CheckFacts(); err != nil {
		return nil, err
	}

	var rows []factRow

	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		// A retry must not append to the rows of the failed attempt.
		rows = nil

		return errors.WithStack(selectFacts(db.WithContext(ctx), selection).Scan(&rows).Error)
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

// selectFacts returns the query of the facts of a selection. Entities are
// selected by subqueries: joined, they would make SQLite read every fact of the
// relation.
func selectFacts(db *gorm.DB, selection ontology.Selection) *gorm.DB {
	entities := func(keys []string) *gorm.DB {
		return db.Model(&FactEntity{}).Select("id").Where("fact_entities.key IN ?", keys)
	}

	query := db.Table("document_facts").
		Select("document_facts.*, documents.source, " +
			"subjects.key AS subject_key, subjects.type AS subject_type, COALESCE(subjects.label, subjects.key) AS subject_label, " +
			"objects.key AS object_key, objects.type AS object_type, COALESCE(objects.label, objects.key) AS object_label").
		Joins("JOIN fact_entities subjects ON subjects.id = document_facts.subject_id").
		Joins("LEFT JOIN fact_entities objects ON objects.id = document_facts.object_id").
		Joins("JOIN documents ON documents.id = subjects.document_id")

	if len(selection.Relations) > 0 {
		query = query.Where("document_facts.relation IN ?", selection.Relations)
	}
	if len(selection.Subjects) > 0 {
		query = query.Where("document_facts.subject_id IN (?)", entities(selection.Subjects))
	}
	if len(selection.Objects) > 0 {
		query = query.Where("document_facts.object_id IN (?)", entities(selection.Objects))
	}
	if len(selection.Collections) > 0 {
		query = query.Where("subjects.document_id IN (SELECT document_id FROM documents_collections WHERE collection_id IN ?)", selection.Collections)
	}

	return query.Order("document_facts.id")
}

func fromFact(fact ontology.Fact) factRow {
	row := factRow{
		DocumentFact: DocumentFact{
			Relation:    fact.Relation,
			ObjectKind:  string(fact.Object.Kind()),
			ValidFrom:   fact.Valid.From.String(),
			ValidTo:     fact.Valid.To.String(),
			Ongoing:     fact.Valid.Ongoing,
			ObservedAt:  fact.ObservedAt.String(),
			SectionID:   string(fact.Evidence.Section),
			StartOffset: fact.Evidence.Start,
			EndOffset:   fact.Evidence.End,
		},
		SubjectKey:   storable(fact.Subject.ID),
		SubjectType:  fact.Subject.Type,
		SubjectLabel: storable(fact.Subject.Label),
	}

	if ref, ok := fact.Object.(ontology.EntityRef); ok {
		row.ObjectKey, row.ObjectType, row.ObjectLabel = storable(ref.ID), ref.Type, storable(ref.Label)
	} else {
		row.ObjectValue = storable(fact.Object.String())
	}

	return row
}

// storable removes what PostgreSQL refuses in a text.
func storable(text string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", "")
}

func (f factRow) fact(source *url.URL) (ontology.Fact, error) {
	fact := ontology.Fact{
		Subject:  ontology.EntityRef{Type: f.SubjectType, ID: f.SubjectKey, Label: f.SubjectLabel},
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
		fact.Object = ontology.EntityRef{Type: f.ObjectType, ID: f.ObjectKey, Label: f.ObjectLabel}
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

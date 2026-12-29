package amoxtli

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/ingest"
	"github.com/bornholm/amoxtli/internal/stopwords"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/query"
	"github.com/bornholm/amoxtli/ontology/suggest"
	"github.com/pkg/errors"
)

// FactsReport tells what RebuildFacts read.
type FactsReport = ingest.FactsReport

// FactOptions restricts the documents whose facts are read. The facts of the
// others count as unknown: they change neither the rows nor the dates.
type FactOptions struct {
	// Collections restricts the documents; empty means all of them.
	Collections []model.CollectionID
	// Filter keeps the documents whose metadata it matches, an access control
	// filter typically.
	Filter index.Filter
}

// newFacts checks the ontology of the options, and returns nil without one.
func newFacts(opts *options, store ingest.Store) (*ingest.Facts, error) {
	if opts.ontology == nil {
		return nil, nil
	}

	factStore, ok := store.(ontology.Store)
	if !ok {
		return nil, errors.Wrap(ErrUnsupported, "WithOntology requires a store implementing ontology.Store")
	}

	if checker, ok := store.(interface{ CheckFacts() error }); ok {
		if err := checker.CheckFacts(); err != nil {
			return nil, errors.WithStack(err)
		}
	}

	// The mistakes of a rule show now rather than on the first document.
	for _, extractor := range opts.extractors {
		if validator, ok := extractor.(interface {
			Validate(schema *ontology.Schema) error
		}); ok {
			if err := validator.Validate(opts.ontology); err != nil {
				return nil, errors.WithStack(err)
			}
		}
	}

	return &ingest.Facts{Schema: opts.ontology, Store: factStore, Extractors: opts.extractors}, nil
}

// Ontology returns the schema given to WithOntology, or nil.
func (c *Codex) Ontology() *ontology.Schema {
	if c.facts == nil {
		return nil
	}
	return c.facts.Schema
}

// QueryFacts runs a query on the facts of the documents. Use query.Parse to
// write it as a text.
func (c *Codex) QueryFacts(ctx context.Context, q query.Query, opts FactOptions) (*query.Result, error) {
	reader, err := c.factReader(opts)
	if err != nil {
		return nil, err
	}

	result, err := query.Run(ctx, c.facts.Schema, reader, q)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return result, nil
}

// EntityCount is an entity with the number of facts about it.
type EntityCount struct {
	ontology.EntityRef
	Facts int
}

// EntityOptions restricts a list of entities.
type EntityOptions struct {
	FactOptions
	// Type keeps the entities of a type and of its subtypes.
	Type string
	// Search keeps the entities whose label or identifier contains it, ignoring
	// case, accents and punctuation.
	Search string
	// Limit bounds the number of entities returned; 0 means no limit.
	Limit int
}

// Entities returns the entities the facts are about, most cited first, with
// their number before the limit. Like Facets, it reads every fact.
func (c *Codex) Entities(ctx context.Context, opts EntityOptions) ([]EntityCount, int, error) {
	reader, err := c.factReader(opts.FactOptions)
	if err != nil {
		return nil, 0, err
	}

	if schema := c.facts.Schema; opts.Type != "" && !schema.IsA(opts.Type, opts.Type) {
		return nil, 0, errors.Wrapf(query.ErrInvalidQuery, "unknown type %q", opts.Type)
	}

	facts, err := reader.ListFacts(ctx, ontology.Selection{})
	if err != nil {
		return nil, 0, errors.WithStack(err)
	}

	type key struct{ typeName, id string }

	counts := map[key]*EntityCount{}
	search := ontology.Slug(opts.Search)

	add := func(ref ontology.EntityRef) {
		if opts.Type != "" && !c.facts.Schema.IsA(ref.Type, opts.Type) {
			return
		}
		if !strings.Contains(ontology.Slug(ref.Label), search) && !strings.Contains(ontology.Slug(ref.ID), search) {
			return
		}
		k := key{ref.Type, ref.ID}
		if counts[k] == nil {
			counts[k] = &EntityCount{EntityRef: ref}
		}
		counts[k].Facts++
	}

	for _, fact := range facts {
		add(fact.Subject)
		if ref, ok := fact.Object.(ontology.EntityRef); ok && !ref.Is(fact.Subject) {
			add(ref)
		}
	}

	entities := make([]EntityCount, 0, len(counts))
	for _, entity := range counts {
		entities = append(entities, *entity)
	}

	slices.SortFunc(entities, func(a, b EntityCount) int {
		return cmp.Or(cmp.Compare(b.Facts, a.Facts), cmp.Compare(a.Type, b.Type), cmp.Compare(a.ID, b.ID))
	})

	total := len(entities)
	if opts.Limit > 0 && total > opts.Limit {
		entities = entities[:opts.Limit]
	}

	return entities, total, nil
}

// RebuildFacts extracts again the facts of the stored documents, those of some
// collections when given, within the call. Their files are not read again, and
// the index is left alone. On an error, the report covers the documents done.
func (c *Codex) RebuildFacts(ctx context.Context, collections ...model.CollectionID) (*FactsReport, error) {
	if c.facts == nil {
		return nil, errors.WithStack(ErrNoOntology)
	}

	report, err := c.facts.Rebuild(ctx, c.store, collections...)

	return report, errors.WithStack(err)
}

// SuggestOntology drafts an ontology from what the stored documents have in
// common, restricted as for QueryFacts. It needs no ontology.
func (c *Codex) SuggestOntology(ctx context.Context, scope FactOptions, opts suggest.Options) (*suggest.Draft, error) {
	if err := scope.Filter.Validate(); err != nil {
		return nil, errors.WithStack(err)
	}

	opts.IgnoredKeys = append(slices.Clone(opts.IgnoredKeys), ingest.MetadataKeyLang)

	survey := &suggest.Survey{}

	if err := ingest.WalkDocuments(ctx, c.store, scope.Collections, func(doc model.PersistedDocument) error {
		if !scope.Filter.Matches(model.Metadata(doc)) {
			return nil
		}
		return survey.Add(doc)
	}); err != nil {
		return nil, errors.WithStack(err)
	}

	return survey.Draft(opts), nil
}

// searchFacts returns the facts to give along with the results of a search.
func (c *Codex) searchFacts(ctx context.Context, text string, opts *SearchOptions) ([]ontology.EntityFacts, error) {
	if !opts.Facts || opts.Cursor != "" {
		return nil, nil
	}

	reader, err := c.factReader(FactOptions{Collections: opts.Collections, Filter: opts.Filter})
	if err != nil {
		return nil, err
	}

	facts, err := ontology.About(ctx, c.facts.Schema, reader, text, ontology.AboutOptions{
		Limit: opts.FactsLimit, IsCommon: stopwords.Contains,
	})

	return facts, errors.WithStack(err)
}

func (c *Codex) factReader(opts FactOptions) (ontology.Reader, error) {
	if c.facts == nil {
		return nil, errors.WithStack(ErrNoOntology)
	}

	reader := &factReader{store: c.facts.Store, collections: opts.Collections}

	if len(opts.Filter) > 0 {
		if err := opts.Filter.Validate(); err != nil {
			return nil, errors.WithStack(err)
		}

		provider, ok := c.store.(ingest.MetadataProvider)
		if !ok {
			return nil, errors.Wrap(ErrUnsupported, "a filter requires a store implementing ingest.MetadataProvider")
		}

		reader.filter, reader.metadata, reader.allowed = opts.Filter, provider, map[string]bool{}
	}

	return reader, nil
}

// factReader reads the facts of the documents a query is allowed to use.
type factReader struct {
	store       ontology.Reader
	collections []model.CollectionID
	filter      index.Filter
	metadata    ingest.MetadataProvider
	// allowed tells whether the document of a source matches the filter.
	allowed map[string]bool
}

// metadataBatchSize bounds the sources asked for at once.
const metadataBatchSize = 500

// ListFacts implements ontology.Reader.
func (r *factReader) ListFacts(ctx context.Context, selection ontology.Selection) ([]ontology.Fact, error) {
	selection.Collections = r.collections

	facts, err := r.store.ListFacts(ctx, selection)
	if err != nil || len(r.filter) == 0 {
		return facts, errors.WithStack(err)
	}

	// The facts of a document share its URL.
	names := map[*url.URL]string{}
	var unknown []string
	for _, fact := range facts {
		if _, exists := names[fact.Evidence.Source]; exists {
			continue
		}
		name := fact.Evidence.Source.String()
		names[fact.Evidence.Source] = name
		if _, exists := r.allowed[name]; !exists {
			unknown = append(unknown, name)
		}
	}

	for batch := range slices.Chunk(unknown, metadataBatchSize) {
		metadata, err := r.metadata.GetDocumentsMetadataBySources(ctx, batch)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		for _, name := range batch {
			// A document deleted meanwhile has no metadata, and is refused.
			values, exists := metadata[name]
			r.allowed[name] = exists && r.filter.Matches(values)
		}
	}

	return slices.DeleteFunc(facts, func(fact ontology.Fact) bool {
		return !r.allowed[names[fact.Evidence.Source]]
	}), nil
}

package mcpserver

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/bornholm/amoxtli"
	"github.com/bornholm/amoxtli/index/filterexpr"
	"github.com/bornholm/amoxtli/ontology/query"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pkg/errors"
)

const (
	// defaultFactRows and maxFactRows bound the rows of a response.
	defaultFactRows = 50
	maxFactRows     = 500
	// maxFactEvidence bounds the passages given for each row.
	maxFactEvidence = 3
	// maxSearchFacts bounds the facts of each entity given along with a search.
	maxSearchFacts = 10
	// maxSearchFactEvidence bounds the passages of each of them.
	maxSearchFactEvidence = 1
)

type queryFactsInput struct {
	Query       string   `json:"query" jsonschema:"the query, in the subset of Cypher given in the description of the tool"`
	Collections []string `json:"collections,omitempty" jsonschema:"only read the documents of these collection labels or IDs"`
	Filters     []string `json:"filters,omitempty" jsonschema:"only read the documents matching these metadata filters, written as for the search tool"`
}

type listEntitiesInput struct {
	Type   string `json:"type,omitempty" jsonschema:"only entities of this type, its subtypes included"`
	Search string `json:"search,omitempty" jsonschema:"only entities whose name contains this text, ignoring case and accents"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum number of entities (default 50)"`

	Collections []string `json:"collections,omitempty" jsonschema:"only read the documents of these collection labels or IDs"`
	Filters     []string `json:"filters,omitempty" jsonschema:"only read the documents matching these metadata filters, written as for the search tool"`
}

type entityResult struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Label string `json:"label"`
	Facts int    `json:"facts"`
}

type listEntitiesOutput struct {
	Entities []entityResult `json:"entities"`
	Total    int            `json:"total"`
}

// registerFacts wires the tools about facts, for a workspace with an ontology.
func (s *Server) registerFacts() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name: "query_facts",
		Description: "Query the facts extracted from the documents: which entities are related, how, and when. Prefer it to search for questions listing, counting, dating or crossing entities; prefer search for explanations. " +
			"An empty answer only means that no document states such a fact in a form the extraction rules read: check the names with list_entities, then try search. " +
			"A row is \"possible\" rather than \"certain\" when the dates neither prove nor exclude it: say so when answering. Evidence gives the documents, and the sections to read with fetch_sections. " +
			"At most 50 rows are returned without a LIMIT; total counts them all.\n\n" +
			query.Describe(s.rt.Codex.Ontology()) + "\nSyntax:\n" + query.Syntax,
	}, s.handleQueryFacts)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "list_entities",
		Description: "List the entities known from the facts, most cited first: how to find the name query_facts expects.",
	}, s.handleListEntities)
}

func (s *Server) handleQueryFacts(ctx context.Context, _ *mcp.CallToolRequest, in queryFactsInput) (*mcp.CallToolResult, *query.Rendered, error) {
	q, err := query.Parse(in.Query)
	if err != nil {
		return nil, nil, err
	}
	if q.Limit == 0 {
		q.Limit = defaultFactRows
	}
	q.Limit = min(q.Limit, maxFactRows)

	options, err := s.factOptions(ctx, in.Collections, in.Filters)
	if err != nil {
		return nil, nil, err
	}

	result, err := s.rt.Codex.QueryFacts(ctx, q, options)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	return nil, query.Render(result, maxFactEvidence), nil
}

func (s *Server) factOptions(ctx context.Context, labels, filters []string) (amoxtli.FactOptions, error) {
	conditions, err := filterexpr.ParseFilters(filters)
	if err != nil {
		return amoxtli.FactOptions{}, err
	}
	collections, err := s.rt.ResolveCollections(ctx, labels, false)
	if err != nil {
		return amoxtli.FactOptions{}, err
	}
	return amoxtli.FactOptions{Collections: collections, Filter: conditions}, nil
}

func (s *Server) handleListEntities(ctx context.Context, _ *mcp.CallToolRequest, in listEntitiesInput) (*mcp.CallToolResult, listEntitiesOutput, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = defaultFactRows
	}

	options, err := s.factOptions(ctx, in.Collections, in.Filters)
	if err != nil {
		return nil, listEntitiesOutput{}, err
	}

	entities, total, err := s.rt.Codex.Entities(ctx, amoxtli.EntityOptions{FactOptions: options, Type: in.Type, Search: in.Search, Limit: min(limit, maxFactRows)})
	if err != nil {
		return nil, listEntitiesOutput{}, errors.WithStack(err)
	}

	out := listEntitiesOutput{Entities: make([]entityResult, len(entities)), Total: total}
	for i, e := range entities {
		out.Entities[i] = entityResult{Type: e.Type, ID: e.ID, Label: e.Label, Facts: e.Facts}
	}

	return nil, out, nil
}

// shareWithFacts fits the facts into half of the content budget of a response,
// and returns what they leave to the sections. The first facts of every entity
// are kept before the next ones; those dropped still count in the totals. A
// budget of 0 means no limit.
func shareWithFacts(about []query.RenderedAbout, budget int) ([]query.RenderedAbout, int, error) {
	if budget <= 0 || len(about) == 0 {
		return about, budget, nil
	}

	// The list has two brackets, and one separator less than elements.
	remaining := budget/2 - 1
	size := func(value any) (int, error) {
		encoded, err := json.Marshal(value)
		// In characters, as the content of the sections, with the separator.
		return utf8.RuneCount(encoded) + 1, errors.WithStack(err)
	}

	kept := make([]query.RenderedAbout, 0, len(about))
	// sources holds the facts of each entity kept.
	sources := make([][]query.RenderedFact, 0, len(about))
	for _, e := range about {
		header := e
		header.Facts = []query.RenderedFact{}
		length, err := size(header)
		if err != nil {
			return nil, 0, err
		}
		if length > remaining {
			continue
		}
		remaining -= length
		kept = append(kept, header)
		sources = append(sources, e.Facts)
	}

	if len(kept) == 0 {
		return kept, budget, nil
	}

	for rank := 0; ; rank++ {
		added := false
		for i := range kept {
			// A fact is only kept after the previous ones, which come first for
			// a reason.
			if len(kept[i].Facts) != rank || rank >= len(sources[i]) {
				continue
			}
			length, err := size(sources[i][rank])
			if err != nil {
				return nil, 0, err
			}
			if length > remaining {
				continue
			}
			remaining -= length
			kept[i].Facts = append(kept[i].Facts, sources[i][rank])
			added = true
		}
		if !added {
			break
		}
	}

	return kept, budget - (budget/2 - remaining), nil
}

package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/ontology/query"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPFacts(t *testing.T) {
	ws, cfg := setupWorkspace(t)
	ctx := context.Background()

	cfg.Ontology.Path = "ontology.yaml"
	if err := os.WriteFile(ws.Resolve(cfg.Ontology.Path), []byte(`
types: [{name: Document}, {name: Topic}]
relations: [{name: covers, from: Document, to: Topic}]
rules:
  - name: topics
    match: {where: ["!type"]}
    subject: {type: Document, value: {heading: 1}}
    facts: [{relation: covers, values: {heading: 2}}]
`), 0o600); err != nil {
		t.Fatal(err)
	}

	server, err := New(ctx, ws, cfg)
	if err != nil {
		t.Fatalf("could not create MCP server: %+v", err)
	}
	defer server.Close()

	if _, err := server.rt.Codex.RebuildFacts(ctx); err != nil {
		t.Fatalf("%+v", err)
	}

	session := connect(t, ctx, server)
	defer session.Close()

	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("%+v", err)
		}
		if tool.Name == "query_facts" && !strings.Contains(tool.Description, "(Document)-[:covers]->(Topic)") {
			t.Errorf("the schema is missing from the description: %s", tool.Description)
		}
	}

	call := func(name string, arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
		if err != nil {
			t.Fatalf("%+v", err)
		}
		return result
	}

	result := call("query_facts", map[string]any{"query": `MATCH (d)-[:covers]->(t {name: "concurrency"}) RETURN d`})
	if result.IsError {
		t.Fatalf("query_facts returned an error: %+v", result.Content)
	}
	var found query.Rendered
	decodeStructured(t, result.StructuredContent, &found)
	if found.Total != 1 || found.Rows[0].Certainty != "certain" {
		t.Fatalf("unexpected result: %+v", found)
	}

	// The evidence leads to the text.
	result = call("fetch_sections", map[string]any{"section_ids": []string{found.Rows[0].Evidence[0].Section}})
	var sections fetchSectionsOutput
	decodeStructured(t, result.StructuredContent, &sections)
	if len(sections.Sections) != 1 {
		t.Errorf("unexpected sections: %+v", sections)
	}

	result = call("list_entities", map[string]any{"type": "Topic", "search": "CONCUR"})
	var entities listEntitiesOutput
	decodeStructured(t, result.StructuredContent, &entities)
	if entities.Total != 1 || entities.Entities[0].ID != "concurrency" {
		t.Errorf("unexpected entities: %+v", entities)
	}

	result = call("list_entities", map[string]any{"filters": []string{"extension=none"}})
	decodeStructured(t, result.StructuredContent, &entities)
	if entities.Total != 0 {
		t.Errorf("unexpected entities with a filter: %+v", entities)
	}

	var searched searchOutput
	result = call("search", map[string]any{"query": "what about CONCURRENCY?", "facts": true})
	decodeStructured(t, result.StructuredContent, &searched)
	if len(searched.Facts) != 1 || searched.Facts[0].Entity.ID != "concurrency" || searched.Facts[0].Total != 1 || searched.Facts[0].Facts[0].Relation != "covers" {
		t.Errorf("unexpected facts: %+v", searched.Facts)
	}
	searched = searchOutput{}
	result = call("search", map[string]any{"query": "what about CONCURRENCY?"})
	decodeStructured(t, result.StructuredContent, &searched)
	if len(searched.Facts) != 0 || len(searched.Results) == 0 {
		t.Errorf("unexpected answer: %+v", searched)
	}

	// A mistake is explained to the agent.
	result = call("query_facts", map[string]any{"query": `MATCH (d)-[:owns]->(t) RETURN d`})
	if text, ok := result.Content[0].(*mcp.TextContent); !result.IsError || !ok || !strings.Contains(text.Text, "known: covers") {
		t.Errorf("unexpected answer: %+v", result.Content)
	}
}

func TestShareWithFacts(t *testing.T) {
	var about []query.RenderedAbout
	for _, name := range []string{"a", "b", "c"} {
		e := query.RenderedAbout{Entity: query.RenderedEntity{ID: name}, Total: 30}
		for range 10 {
			e.Facts = append(e.Facts, query.RenderedFact{Relation: strings.Repeat("r", 100)})
		}
		about = append(about, e)
	}

	kept, left, err := shareWithFacts(about, 4000)
	if err != nil {
		t.Fatalf("%+v", err)
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	// The separators are not counted.
	if len(encoded) > 2000+50 || left < 2000 || left > 4000-len(encoded)+50 {
		t.Errorf("%d bytes of facts leave %d characters out of 4000", len(encoded), left)
	}
	for _, e := range kept {
		if len(kept) != 3 || len(e.Facts) == 0 || len(e.Facts) == 10 || e.Total != 30 {
			t.Errorf("unexpected share: %d entities, %d facts out of %d", len(kept), len(e.Facts), e.Total)
		}
	}

	// An entity too long to fit does not take the next ones, nor their facts,
	// with it, and characters are counted rather than bytes.
	long := query.RenderedAbout{Entity: query.RenderedEntity{ID: strings.Repeat("l", 3000)}}
	short := query.RenderedAbout{Entity: query.RenderedEntity{ID: strings.Repeat("é", 1500)}, Facts: []query.RenderedFact{{Relation: "short"}}, Total: 1}
	if kept, _, _ := shareWithFacts([]query.RenderedAbout{long, short}, 4000); len(kept) != 1 || len(kept[0].Facts) != 1 || kept[0].Facts[0].Relation != "short" {
		t.Errorf("unexpected share after a long entity: %+v", kept)
	}

	// Too small a budget, and none.
	if kept, left, _ := shareWithFacts(about, 20); len(kept) != 0 || left != 20 {
		t.Errorf("unexpected share of a small budget: %d entities, %d left", len(kept), left)
	}
	if kept, left, _ := shareWithFacts(about, 0); len(kept[0].Facts) != 10 || left != 0 {
		t.Errorf("unexpected share without a budget: %d facts, %d left", len(kept[0].Facts), left)
	}
}

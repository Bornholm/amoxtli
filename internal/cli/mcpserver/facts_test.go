package mcpserver

import (
	"context"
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

	// A mistake is explained to the agent.
	result = call("query_facts", map[string]any{"query": `MATCH (d)-[:owns]->(t) RETURN d`})
	if text, ok := result.Content[0].(*mcp.TextContent); !result.IsError || !ok || !strings.Contains(text.Text, "known: covers") {
		t.Errorf("unexpected answer: %+v", result.Content)
	}
}

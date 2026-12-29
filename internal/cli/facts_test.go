package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/ontology/query"
)

const testOntology = `
types:
  - name: Project
  - name: Software
    entities: [{label: PostgreSQL}]
relations:
  - {name: uses, from: Project, to: Software}
rules:
  - name: tools
    match: {source: "projects/*.md"}
    subject: {type: Project, value: {heading: 1}}
    facts:
      - relation: uses
        values: {list_under: [Tools]}
`

func TestCLIFacts(t *testing.T) {
	root := t.TempDir()

	write := func(path, content string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("projects/boreal.md", "# Boreal\n\n## Tools\n\n- Go\n- Postgres\n")
	write("projects/draft.md", "No title yet.\n")
	mustRunCLI(t, "-C", root, "init")
	mustRunCLI(t, "-C", root, "add", filepath.Join(root, "projects", "boreal.md"), filepath.Join(root, "projects", "draft.md"))

	const uses = `MATCH (p)-[:uses]->(s) RETURN p, s`

	if output, err := runCLI(t, "-C", root, "facts", "query", uses); err == nil || !strings.Contains(err.Error(), "ontology.path") {
		t.Errorf("expected to be told about ontology.path, got %v: %s", err, output)
	}

	// Enabled on a corpus already indexed.
	config := filepath.Join(root, ".amoxtli", "config.yaml")
	content, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	write(".amoxtli/config.yaml", string(content)+"\nontology:\n  path: ontology.yaml\n")
	write(".amoxtli/ontology.yaml", testOntology)

	if output := mustRunCLI(t, "-C", root, "facts", "query", uses); !strings.Contains(output, "No facts") {
		t.Errorf("unexpected output: %s", output)
	}
	output := mustRunCLI(t, "-C", root, "facts", "rebuild")
	if !strings.Contains(output, "2 facts extracted from 2 documents") || !strings.Contains(output, "draft.md: rule \"tools\": no Project found") {
		t.Errorf("unexpected output: %s", output)
	}

	if output := mustRunCLI(t, "-C", root, "facts", "query", uses); !strings.Contains(output, "Boreal  Go        certain    file://") {
		t.Errorf("unexpected output: %s", output)
	}

	// An alias added later applies once the facts are rebuilt.
	write(".amoxtli/ontology.yaml", strings.Replace(testOntology, "{label: PostgreSQL}", "{label: PostgreSQL, aliases: [Postgres]}", 1))
	mustRunCLI(t, "-C", root, "facts", "rebuild")

	var result query.Rendered
	if err := json.Unmarshal([]byte(mustRunCLI(t, "-C", root, "--json", "facts", "query", `MATCH (p)-[:uses]->(s {name: "postgresql"}) RETURN p.name, s`)), &result); err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 || result.Rows[0].Values[0] != "Boreal" || result.Rows[0].Evidence[0].Section == "" {
		t.Errorf("unexpected result: %+v", result)
	}

	if output := mustRunCLI(t, "-C", root, "facts", "entities", "--type", "Software"); !strings.Contains(output, "postgresql") || strings.Contains(output, "Boreal") {
		t.Errorf("unexpected output: %s", output)
	}
	if output := mustRunCLI(t, "-C", root, "facts", "schema"); !strings.Contains(output, "(Project)-[:uses]->(Software)") {
		t.Errorf("unexpected output: %s", output)
	}

	// New documents need no rebuild.
	write("projects/austral.md", "# Austral\n\n## Tools\n\n- Rust\n")
	mustRunCLI(t, "-C", root, "add", filepath.Join(root, "projects", "austral.md"))
	if output := mustRunCLI(t, "-C", root, "facts", "query", uses); !strings.Contains(output, "Austral") {
		t.Errorf("unexpected output: %s", output)
	}

	write(".amoxtli/ontology.yaml", strings.Replace(testOntology, "relation: uses", "relation: owns", 1))
	if _, err := runCLI(t, "-C", root, "facts", "schema"); err == nil || !strings.Contains(err.Error(), "ontology.yaml") || !strings.Contains(err.Error(), "owns") {
		t.Errorf("expected the mistake to be located, got %v", err)
	}
}

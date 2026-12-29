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

	if _, err := runCLI(t, "-C", root, "search", "--facts", "Boreal"); err == nil || !strings.Contains(err.Error(), "ontology.path") {
		t.Errorf("expected to be told about ontology.path, got %v", err)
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

	const question = "What does boreal do with postgres?"
	if output := mustRunCLI(t, "-C", root, "search", "--facts", question); !strings.Contains(output, "Boreal uses PostgreSQL") {
		t.Errorf("unexpected output: %s", output)
	}
	if output := mustRunCLI(t, "-C", root, "search", question); strings.Contains(output, "Boreal uses PostgreSQL") {
		t.Errorf("unexpected output without --facts: %s", output)
	}
	var searched searchOutput
	if err := json.Unmarshal([]byte(mustRunCLI(t, "-C", root, "--json", "search", "--facts", question)), &searched); err != nil {
		t.Fatal(err)
	}
	if len(searched.Facts) != 2 || searched.Facts[0].Mention != "boreal" || searched.Facts[1].Facts[0].Evidence[0].Section == "" {
		t.Errorf("unexpected facts: %+v", searched.Facts)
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

func TestCLIFactsSuggest(t *testing.T) {
	root := t.TempDir()

	var files []string
	for _, name := range []string{"boreal", "austral", "zenith"} {
		path := filepath.Join(root, name+".md")
		if err := os.WriteFile(path, []byte("---\nowner: ["+name[:1]+", ada]\n---\n\n# "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, path)
	}

	mustRunCLI(t, "-C", root, "init")
	if _, err := runCLI(t, "-C", root, "facts", "suggest"); err == nil || !strings.Contains(err.Error(), "extends: documents") {
		t.Errorf("expected to be told about the default model, got %v", err)
	}
	mustRunCLI(t, append([]string{"-C", root, "add"}, files...)...)

	// File metadata are not suggested.
	if output := mustRunCLI(t, "-C", root, "facts", "suggest"); !strings.Contains(output, "{name: owner,") || strings.Contains(output, "mtime") || strings.Contains(output, "size") {
		t.Errorf("unexpected output: %s", output)
	}

	ontology := filepath.Join(root, ".amoxtli", "ontology.yaml")
	mustRunCLI(t, "-C", root, "facts", "suggest", "-o", ontology)
	if _, err := runCLI(t, "-C", root, "facts", "suggest", "-o", ontology); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("expected the file to be kept, got %v", err)
	}

	config, err := os.OpenFile(filepath.Join(root, ".amoxtli", "config.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.WriteString("\nontology:\n  path: ontology.yaml\n"); err != nil {
		t.Fatal(err)
	}
	if err := config.Close(); err != nil {
		t.Fatal(err)
	}

	mustRunCLI(t, "-C", root, "facts", "rebuild")
	if output := mustRunCLI(t, "-C", root, "facts", "query", `MATCH (d)-[:owner]->({name: "z"}) RETURN d`); !strings.Contains(output, "zenith") || strings.Contains(output, "boreal") {
		t.Errorf("unexpected output: %s", output)
	}
}

// TestCLIFactsCode checks that the files of a Go module are related to each
// other, whether their sources are absolute or not.
func TestCLIFactsCode(t *testing.T) {
	for name, relative := range map[string]bool{"absolute": false, "relative": true} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for path, content := range map[string]string{
				"go.mod":         "module example.net/app // the application\n",
				"main.go":        "package main\n\nimport \"example.net/app/store\"\n\nfunc main() { store.Open() }\n",
				"store/store.go": "package store\n\nfunc Open() {}\n",
			} {
				path = filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			mustRunCLI(t, "-C", root, "init")
			config, err := os.OpenFile(filepath.Join(root, ".amoxtli", "config.yaml"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := config.WriteString("\nontology:\n  path: ontology.yaml\n"); err != nil {
				t.Fatal(err)
			}
			if err := config.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".amoxtli", "ontology.yaml"), []byte("extends: [documents, code]\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			add := []string{"-C", root, "add", filepath.Join(root, "main.go"), filepath.Join(root, "store", "store.go")}
			if relative {
				add = append(add, "--base-dir", root)
			}
			mustRunCLI(t, add...)

			output := mustRunCLI(t, "-C", root, "facts", "query", `MATCH (a)-[:calls]->(b)<-[:declares]-(f)-[:in_module]->(m) RETURN a, b, m`)
			if !strings.Contains(output, "example.net/app.main  example.net/app/store.Open  example.net/app ") {
				t.Errorf("unexpected output: %s", output)
			}
		})
	}
}

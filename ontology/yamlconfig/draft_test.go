package yamlconfig_test

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/extract"
	"github.com/bornholm/amoxtli/ontology/suggest"
	"github.com/bornholm/amoxtli/ontology/yamlconfig"
)

func survey(t testing.TB, contents map[string]string) *suggest.Survey {
	t.Helper()

	survey := &suggest.Survey{}
	for path, content := range contents {
		doc, err := markdown.Parse([]byte(content))
		if err != nil {
			t.Skip("not a document")
		}
		doc.SetSource(&url.URL{Scheme: "file", Path: path})
		if err := survey.Add(doc); err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
	}

	return survey
}

// checkDraft writes a draft, reads it again, and checks that nothing changed.
func checkDraft(t testing.TB, draft *suggest.Draft) (string, *yamlconfig.Config) {
	t.Helper()

	schema, err := draft.Schema()
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	var b bytes.Buffer
	if err := yamlconfig.WriteDraft(&b, draft); err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	config, err := yamlconfig.Parse(bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatalf("unexpected error: %+v\n%s", err, b.String())
	}

	if want := draft.ExtractRules(); !reflect.DeepEqual(config.Rules, want) {
		t.Errorf("expected the rules\n%+v\ngot\n%+v\n%s", want, config.Rules, b.String())
	}
	if !reflect.DeepEqual(config.Schema.Types(), schema.Types()) || len(config.Schema.Relations()) != len(schema.Relations()) {
		t.Errorf("expected the schema %+v, got %+v", schema, config.Schema)
	}

	return b.String(), config
}

func TestDraft(t *testing.T) {
	contents := map[string]string{}
	for i, name := range []string{"Boreal", "Austral", "Zenith", "Nadir"} {
		contents[fmt.Sprintf("/corpus/projects/%d/sheet.md", i)] = fmt.Sprintf(
			"---\nTitle: %s\ncustomer: %s\nbudget: %d\ndate: 2020-0%d-01\nstage: open\npicture: /img/%d.png\n"+
				"pitch: A rather long sentence about the project number %d\n---\n\n# Sheet\n\n## Tools used\n\n- Go, SQL\n- Rust %d\n",
			name, []string{"Acme", "Umbrella"}[i%2], i*100, i+1, i, i, i)
		contents[fmt.Sprintf("/corpus/people/%d.md", i)] = fmt.Sprintf("---\nname: P%d\nemail: p%d@example.net\ncustomer: Acme\n---\n", i, i)
	}
	contents["/corpus/README.md"] = "| Project | Manager | From |\n|---|---|---|\n| Boreal | Ada | 2019 |\n| Austral | Ada | 2020 |\n| Zenith | Linus | 2020 |\n| Nadir | Ada | 2021 |\n| Fifth | - | 2021 |\n\n" +
		"| A | A |\n|---|---|\n| 1 | 2 |\n| 1 | 2 |\n| 1 | 2 |\n| 1 | 2 |\n| 1 | 2 |\n"

	draft := survey(t, contents).Draft(suggest.Options{IgnoredKeys: []string{"Email"}})
	text, config := checkDraft(t, draft)

	var relations []string
	for _, r := range config.Schema.Relations() {
		relations = append(relations, fmt.Sprintf("%s: %s -> %s%s", r.Name, r.From, strings.TrimPrefix(string(r.Kind), "entity"), r.To))
	}
	slices.Sort(relations)
	if want := []string{
		"budget: Projects -> number",
		"customer: Entry -> Customer",
		"from: Project -> date",
		"manager: Project -> Manager",
		"tools_used: Projects -> ToolsUsed",
	}; !slices.Equal(relations, want) {
		t.Errorf("expected the relations %q, got %q", want, relations)
	}

	// What was left out is told.
	for _, want := range []string{`- stage: always "open"`, "- picture: images", "- pitch: sentences", "# extends: documents", `Examples: "Acme", "Umbrella"`} {
		if !strings.Contains(text, want) && !strings.Contains(text, strings.ReplaceAll(want, `"Acme", "Umbrella"`, `"Umbrella", "Acme"`)) {
			t.Errorf("expected %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "email") {
		t.Errorf("an ignored key was suggested:\n%s", text)
	}

	// The draft works as it is.
	doc, err := markdown.Parse([]byte(contents["/corpus/projects/0/sheet.md"]))
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	doc.SetSource(&url.URL{Scheme: "file", Path: "/elsewhere/corpus/projects/0/sheet.md"})
	extraction, err := ontology.Extract(context.Background(), config.Schema, doc, config.Rules)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	var stated []string
	for _, fact := range extraction.Facts {
		stated = append(stated, fmt.Sprintf("%s %s %s @%s", fact.Subject, fact.Relation, fact.Object, fact.ObservedAt))
	}
	slices.Sort(stated)
	if want := []string{
		"Boreal budget 0 @2020-01-01", "Boreal customer Acme @2020-01-01", "Boreal tools_used Go @2020-01-01",
		"Boreal tools_used Rust 0 @2020-01-01", "Boreal tools_used SQL @2020-01-01",
	}; !slices.Equal(stated, want) {
		t.Errorf("expected the facts %q, got %q", want, stated)
	}

	if empty := survey(t, map[string]string{"/a.md": "Nothing."}).Draft(suggest.Options{}); len(empty.Rules) != 0 || empty.Documents != 1 {
		t.Errorf("unexpected draft: %+v", empty)
	}
}

// FuzzDraft checks that a draft is always valid, whatever the titles, keys and
// folders of the corpus hold.
func FuzzDraft(f *testing.F) {
	f.Add("a*[b", "123 yes", "| x: | no |", "# \"q\" \\ \u2028 {a: b}, it's")
	f.Add("Entry", "Entry", "type", "null")
	f.Add("été", "id", "C++", "~")
	f.Add("document", "title", "title", "author")

	f.Fuzz(func(t *testing.T, folder, key, title, value string) {
		for _, text := range []string{folder, key, title, value} {
			if !utf8.ValidString(text) {
				t.Skip("replaced in the draft")
			}
		}

		contents := map[string]string{}
		for i := range 4 {
			row := fmt.Sprintf("| %s%d | %s |\n", value, i, value)
			contents[fmt.Sprintf("/c/%s/%d.md", folder, i)] = fmt.Sprintf("---\n%q: [%q, v%d]\n%q: %d\n---\n\n## %s\n\n- %s\n- %d\n\n| %s | %s |\n|---|---|\n%s%s",
				key, value, i, "n "+title, i, title, value, i, key, title, row, row)
			contents[fmt.Sprintf("/c/other/%d.md", i)] = fmt.Sprintf("---\n%q: [%q, v%d]\n---\n", key, value, i)
		}

		checkDraft(t, survey(t, contents).Draft(suggest.Options{}))
	})
}

// TestDraftInvalidText checks that a stray byte, which YAML cannot hold, is
// replaced.
func TestDraftInvalidText(t *testing.T) {
	draft := &suggest.Draft{
		Types: []suggest.Type{{Name: "Page"}},
		Rules: []suggest.Rule{{Rule: extract.Rule{Name: "stray \xff byte", Subject: extract.Entity("Page", extract.Heading(1))}}},
	}

	var b strings.Builder
	if err := yamlconfig.WriteDraft(&b, draft); err != nil {
		t.Fatalf("%+v", err)
	}
	config, err := yamlconfig.Parse(strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("%+v\n%s", err, b.String())
	}
	if name := config.Rules[0].Name; name != "stray \uFFFD byte" {
		t.Errorf("unexpected name %q", name)
	}
}

// TestDraftExtended checks that the names the model of the documents declares
// too are told, and that nothing else prevents from adding it.
func TestDraftExtended(t *testing.T) {
	contents := map[string]string{}
	for i := range 4 {
		contents[fmt.Sprintf("/c/%d.md", i)] = fmt.Sprintf("---\ntitle: T%d\nAuthor: A%d\nclient: C%d\n---\n", i, i%2, i%2)
	}
	text, _ := checkDraft(t, survey(t, contents).Draft(suggest.Options{}))
	if !strings.Contains(text, "declares author too") {
		t.Errorf("the conflict is not told:\n%s", text)
	}

	extended := strings.ReplaceAll(strings.Replace(text, "# extends", "extends", 1), "name: author", "name: writer")
	extended = strings.ReplaceAll(extended, "relation: author", "relation: writer")
	if _, err := yamlconfig.Parse(strings.NewReader(extended)); err != nil {
		t.Errorf("unexpected error: %+v\n%s", err, extended)
	}
}

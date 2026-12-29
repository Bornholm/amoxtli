package extract_test

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/markdown"
	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/extract"
	"github.com/pkg/errors"
)

func parse(t *testing.T, source, content string) *markdown.Document {
	t.Helper()

	doc, err := markdown.Parse([]byte(content))
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	u, err := url.Parse(source)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	doc.SetSource(u)

	return doc
}

func newSchema(t *testing.T, declarations ...ontology.Declaration) *ontology.Schema {
	t.Helper()

	schema, err := ontology.NewSchema(append([]ontology.Declaration{
		ontology.Type("Thing"),
		ontology.Attribute("text", "Thing", ontology.KindText),
		ontology.Attribute("number", "Thing", ontology.KindNumber),
		ontology.Attribute("flag", "Thing", ontology.KindBool),
		ontology.Attribute("date", "Thing", ontology.KindDate),
	}, declarations...)...)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	return schema
}

// selected returns the texts a selector finds in a document.
func selected(t *testing.T, doc *markdown.Document, each extract.Scope, selector extract.Selector) []string {
	t.Helper()

	rule := extract.Rule{
		Each:    each,
		Subject: extract.Entity("Thing", extract.Const("subject")),
		Facts:   []extract.FactRule{{Relation: "text", Values: selector}},
	}

	extraction, err := ontology.Extract(context.Background(), newSchema(t), doc, rule)
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	texts := []string{}
	for _, fact := range extraction.Facts {
		texts = append(texts, fact.Object.String())
	}

	return texts
}

func TestSourceGlob(t *testing.T) {
	for _, tc := range []struct {
		pattern, source string
		want            bool
	}{
		{"*.md", "file:///corpus/a.md", true},
		{"projects/*.md", "file:///corpus/projects/a.md", true},
		{"projects/*.md", "file:///corpus/projects/web/a.md", false},
		{"projects/*.md", "file:///corpus/old-projects/a.md", false},
		{"projects/**/*.md", "file:///corpus/projects/a.md", true},
		{"projects/**/*.md", "file:///corpus/projects/web/x/a.md", true},
		{"projects/**", "file:///corpus/projects/web/a.txt", true},
		{"/projects/*.md", "file:///projects/a.md", true},
		{"/projects/*.md", "file:///corpus/projects/a.md", false},
		{"**/**/**/z.md", "file:///a/b/c/d/e/f/g.md", false},
		{"docs/*", "https://example.net/docs/page?v=2", true},
		{"R%C3%A9ponses/*", "file:///corpus/R%C3%A9ponses/a.md", false},
		{"Réponses/*", "file:///corpus/R%C3%A9ponses/a.md", true},
		{"isbn:*", "urn:isbn:0451450523", true},
	} {
		if got := extract.SourceGlob(tc.pattern).Match(parse(t, tc.source, "x")); got != tc.want {
			t.Errorf("%q on %q: expected %t, got %t", tc.pattern, tc.source, tc.want, got)
		}
	}
}

func TestWhere(t *testing.T) {
	doc := parse(t, "file:///a.md", "---\ntype: note\ntags: [a, b]\n---\nx")

	if !extract.Where(index.Eq("type", "note"), index.Any("tags", "b")).Match(doc) {
		t.Error("expected the document to match")
	}
	if extract.Where(index.Eq("type", "other")).Match(doc) {
		t.Error("expected the document not to match")
	}
}

func TestSelectors(t *testing.T) {
	doc := parse(t, "file:///corpus/2024-04/tender.md", `---
tags: [One, " ", 2, true]
pages: 1500000
---

# Main **title**

- before

## A & B &amp; C

- first `+"`x_y`"+`
  - nested
- [second](https://example.net)
- ~~withdrawn~~

> - quoted

## Other

- after

## a, b, c

1. again
`)

	for _, tc := range []struct {
		name     string
		selector extract.Selector
		want     []string
	}{
		{"list metadata", extract.Metadata("tags"), []string{"One", "2", "true"}},
		{"number metadata", extract.Metadata("pages"), []string{"1500000"}},
		{"missing metadata", extract.Metadata("missing"), []string{}},
		{"heading", extract.Heading(1), []string{"Main title"}},
		{"headings", extract.Heading(2), []string{"A & B & C", "Other", "a, b, c"}},
		{"list", extract.ListUnder("a b c"), []string{"first x_y nested", "second", "again"}},
		{"lists", extract.ListUnder("Other", "missing"), []string{"after"}},
		{"path", extract.SourcePath(`(\d{4}-\d{2})/`), []string{"2024-04"}},
		{"path without group", extract.SourcePath(`\d{4}`), []string{"2024"}},
		{"path without match", extract.SourcePath(`z`), []string{}},
		{"constant", extract.Const("x", "y"), []string{"x", "y"}},
		{"first", extract.First(extract.Metadata("missing"), extract.Heading(2)), []string{"A & B & C"}},
		{"split, a separator in another", extract.Split(extract.Const("a e b et c", "\x00d"), " e ", " et "), []string{"a", "b", "c", "\x00d"}},
		{"metadata in another case", extract.Metadata("TITLE"), selected(t, doc, nil, extract.Metadata("title"))},
		{"split", extract.Split(extract.Const("a, b/c", "d,,e"), ",", "/"), []string{"a", "b", "c", "d", "e"}},
		{"field without scope", extract.Field("x"), []string{}},
	} {
		if got := selected(t, doc, nil, tc.selector); !slices.Equal(got, tc.want) {
			t.Errorf("%s: expected %q, got %q", tc.name, tc.want, got)
		}
	}
}

func TestScopes(t *testing.T) {
	doc := parse(t, "file:///a.md", `
| Name | Role | Name |
|------|------|------|
| **Ada** | dev \| ops | x |
| Bob |

| Other |
|-------|
| no    |

Ada left in 2019, Bob
left in 2020.

> Eve left in 2021.

- Mallory left

~~~
Code left in 2022
~~~
`)

	left := extract.Matches(`(?P<who>\w+) left(?: in (?P<year>\d{4}))?`)

	for _, tc := range []struct {
		name     string
		each     extract.Scope
		selector extract.Selector
		want     []string
	}{
		{"cells", extract.Rows("name", "ROLE"), extract.Field("Name"), []string{"Ada", "Bob"}},
		{"missing cells", extract.Rows("name"), extract.Field("role"), []string{"dev | ops"}},
		{"unknown columns", extract.Rows("name", "other"), extract.Field("name"), []string{}},
		{"groups", left, extract.Field("who"), []string{"Ada", "Bob", "Eve", "Mallory"}},
		{"optional groups", left, extract.Field("year"), []string{"2019", "2020", "2021"}},
	} {
		if got := selected(t, doc, tc.each, tc.selector); !slices.Equal(got, tc.want) {
			t.Errorf("%s: expected %q, got %q", tc.name, tc.want, got)
		}
	}
}

func TestValues(t *testing.T) {
	schema := newSchema(t)
	doc := parse(t, "file:///a.md", "x")

	read := func(relation, text string) (*ontology.Extraction, error) {
		return ontology.Extract(context.Background(), schema, doc, extract.Rule{
			Subject:     extract.Entity("Thing", extract.Const("subject")),
			Facts:       []extract.FactRule{{Relation: relation, Values: extract.Const(text)}},
			DateLayouts: []string{"02/01/2006"},
		})
	}

	for _, tc := range []struct {
		relation, text string
		want           ontology.Value
	}{
		{"number", "-12.5", ontology.Number(-12.5)},
		{"flag", "True", ontology.Bool(true)},
		{"date", "03/04/2024", ontology.Day(2024, 4, 3)},
		{"date", "2024-04", ontology.Month(2024, 4)},
		{"text", "-", ontology.Text("-")},
	} {
		extraction, err := read(tc.relation, tc.text)
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		if len(extraction.Facts) != 1 || !ontology.SameValue(extraction.Facts[0].Object, tc.want) {
			t.Errorf("%s %q: expected %s, got %+v", tc.relation, tc.text, tc.want, extraction)
		}
	}

	for _, tc := range [][2]string{{"number", "12,5"}, {"number", "NaN"}, {"flag", "1"}, {"date", "04/2024"}} {
		extraction, err := read(tc[0], tc[1])
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		if len(extraction.Facts) != 0 || len(extraction.Issues) != 1 {
			t.Errorf("%s %q: expected an issue, got %+v", tc[0], tc[1], extraction)
		}
	}

	extraction, err := read("number", "-")
	if err != nil || len(extraction.Facts) != 0 || len(extraction.Issues) != 0 {
		t.Errorf("expected a dash to mean nothing, got %+v, %v", extraction, err)
	}
}

func TestPeriods(t *testing.T) {
	period := func(end string, rule extract.FactRule) (ontology.Period, int) {
		rule.Relation, rule.Values, rule.From, rule.To = "text", extract.Const("x"), extract.Const("2019"), extract.Const(end)

		extraction, err := ontology.Extract(context.Background(), newSchema(t), parse(t, "file:///a.md", "x"), extract.Rule{
			Subject: extract.Entity("Thing", extract.Const("subject")),
			Facts:   []extract.FactRule{rule},
		})
		if err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		if len(extraction.Facts) == 0 {
			return ontology.Period{}, len(extraction.Issues)
		}

		return extraction.Facts[0].Valid, len(extraction.Issues)
	}

	present := []string{"Présent"}

	for _, tc := range []struct {
		name   string
		end    string
		rule   extract.FactRule
		want   ontology.Period
		issues int
	}{
		{"known end", "2020", extract.FactRule{Ongoing: true}, ontology.Between(ontology.Year(2019), ontology.Year(2020)), 0},
		{"no end", "", extract.FactRule{}, ontology.Period{From: ontology.Year(2019)}, 0},
		{"no end, ongoing", "-", extract.FactRule{Ongoing: true}, ontology.Since(ontology.Year(2019)), 0},
		{"ongoing text", "present", extract.FactRule{OngoingTexts: present}, ontology.Since(ontology.Year(2019)), 0},
		// Whatever it means, there is an end: the fact is not ongoing.
		{"unreadable end", "soon", extract.FactRule{Ongoing: true, OngoingTexts: present}, ontology.Period{From: ontology.Year(2019)}, 1},
		{"end before the start", "2018", extract.FactRule{}, ontology.Period{}, 1},
	} {
		got, issues := period(tc.end, tc.rule)
		if !got.Equal(tc.want) || issues != tc.issues {
			t.Errorf("%s: expected %+v and %d issues, got %+v and %d", tc.name, tc.want, tc.issues, got, issues)
		}
	}
}

func TestEvidence(t *testing.T) {
	const content = "# Main\n\nIntro.\n\n## Part\n\n| Name | Number |\n|---|---|\n| Ada | 12 |\n\n## End\n\nx\n"

	doc := parse(t, "file:///a.md", content)

	extraction, err := ontology.Extract(context.Background(), newSchema(t), doc, extract.Rule{
		Each:    extract.Rows("Name"),
		Subject: extract.Entity("Thing", extract.Field("Name")),
		Facts: []extract.FactRule{
			{Relation: "number", Values: extract.Field("Number")},
			{Relation: "text", Values: extract.Const("fixed")},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}
	if len(extraction.Facts) != 2 {
		t.Fatalf("expected 2 facts, got %+v", extraction)
	}

	// A value without a position of its own is located by its record.
	for i, want := range []string{"12", "Ada | 12"} {
		evidence := extraction.Facts[i].Evidence
		if got := strings.TrimSpace(content[evidence.Start:evidence.End]); got != want {
			t.Errorf("fact %d: expected the passage %q, got %q", i, want, got)
		}

		var section model.Section
		if err := model.WalkSections(doc, func(s model.Section) error {
			if s.ID() == evidence.Section {
				section = s
			}
			return nil
		}); err != nil {
			t.Fatalf("unexpected error: %+v", err)
		}
		if section == nil {
			t.Fatalf("fact %d: unknown section %q", i, evidence.Section)
		}
		if got, err := section.Content(); err != nil || !strings.HasPrefix(string(got), "## Part") {
			t.Errorf("fact %d: expected the section \"Part\", got %q, %v", i, got, err)
		}
	}
}

func TestInvalidRules(t *testing.T) {
	schema := newSchema(t, ontology.Type("Other"))

	valid := func() extract.Rule {
		return extract.Rule{
			Name:    "tested",
			Subject: extract.Entity("Thing", extract.Heading(1)),
			Facts:   []extract.FactRule{{Relation: "text", Values: extract.Heading(2)}},
		}
	}
	if err := valid().Validate(schema); err != nil {
		t.Fatalf("unexpected error: %+v", err)
	}

	for name, change := range map[string]func(r *extract.Rule){
		"unknown type":     func(r *extract.Rule) { r.Subject.Type = "Missing" },
		"other type":       func(r *extract.Rule) { r.Subject.Type = "Other" },
		"no subject":       func(r *extract.Rule) { r.Subject.From = nil },
		"unknown relation": func(r *extract.Rule) { r.Facts[0].Relation = "missing" },
		"no values":        func(r *extract.Rule) { r.Facts[0].Values = nil },
		"date layout":      func(r *extract.Rule) { r.DateLayouts = []string{"02/01"} },
		"glob":             func(r *extract.Rule) { r.Match = extract.SourceGlob("a/[b") },
		"empty glob":       func(r *extract.Rule) { r.Match = extract.SourceGlob("") },
		"filter key":       func(r *extract.Rule) { r.Match = extract.Where(index.Eq("a b", 1)) },
		"no columns":       func(r *extract.Rule) { r.Each = extract.Rows() },
		"expression":       func(r *extract.Rule) { r.Each = extract.Matches("(") },
		"no named group":   func(r *extract.Rule) { r.Each = extract.Matches("(a)") },
		"heading level":    func(r *extract.Rule) { r.Subject.From = extract.Heading(0) },
		"list title":       func(r *extract.Rule) { r.Facts[0].Values = extract.ListUnder() },
		"field name":       func(r *extract.Rule) { r.Facts[0].From = extract.Field("") },
		"path expression":  func(r *extract.Rule) { r.ObservedAt = extract.SourcePath("(") },
		"nested selector":  func(r *extract.Rule) { r.Facts[0].To = extract.First(extract.Heading(9)) },
		"nil selector":     func(r *extract.Rule) { r.Facts[0].Values = extract.Split(nil, ",") },
		"separator":        func(r *extract.Rule) { r.Facts[0].Values = extract.Split(extract.Heading(1), "") },
	} {
		rule := valid()
		change(&rule)
		if err := rule.Validate(schema); !errors.Is(err, extract.ErrInvalidRule) {
			t.Errorf("%s: expected ErrInvalidRule, got %v", name, err)
		}

		// Even on a document the rule does not match.
		if _, err := ontology.Extract(context.Background(), schema, parse(t, "file:///a.txt", "x"), rule); !errors.Is(err, extract.ErrInvalidRule) {
			t.Errorf("%s: expected the extraction to fail, got %v", name, err)
		}
	}
}

func TestResolverFailureFailsTheDocument(t *testing.T) {
	failure := errors.New("directory unreachable")
	schema := newSchema(t, ontology.Type("Person", ontology.WithResolver(ontology.ResolverFunc(
		func(context.Context, string) (ontology.EntityRef, bool, error) {
			return ontology.EntityRef{}, false, failure
		},
	))), ontology.Relation("by", "Thing", "Person"))

	_, err := ontology.Extract(context.Background(), schema, parse(t, "file:///a.md", "# T"), extract.Rule{
		Subject: extract.Entity("Thing", extract.Heading(1)),
		Facts:   []extract.FactRule{{Relation: "by", Values: extract.Const("Ada")}},
	})
	if !errors.Is(err, failure) {
		t.Errorf("expected the error of the resolver, got %v", err)
	}
}

func TestLinks(t *testing.T) {
	doc := parse(t, "file:///docs/a/guide.md", "See [one](../b/one.md#part), **[two](two%20words.md)** and [three][ref].\n\n"+
		"[here](#top) [self](guide.md) [web](https://example.net/x.md) [mail](mailto:ada@example.net) ![image](image.png) [bad](%zz)\n\n[ref]: /three.md\n")

	want := []string{"file:///docs/b/one.md", "file:///docs/a/two%20words.md", "file:///three.md"}
	if got := selected(t, doc, nil, extract.Links()); !slices.Equal(got, want) {
		t.Errorf("expected %q, got %q", want, got)
	}
	if got := selected(t, doc, nil, extract.Source()); !slices.Equal(got, []string{"file:///docs/a/guide.md"}) {
		t.Errorf("unexpected source: %q", got)
	}

	site := parse(t, "https://example.net/a/", "[b](/b?page=2) [other](https://example.org/b)")
	if got := selected(t, site, nil, extract.Links()); !slices.Equal(got, []string{"https://example.net/b?page=2"}) {
		t.Errorf("unexpected links of a site: %q", got)
	}
}

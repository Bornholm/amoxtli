package yamlconfig

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/documents"
	"github.com/bornholm/amoxtli/ontology/extract"
	"github.com/bornholm/amoxtli/ontology/suggest"
	"github.com/pkg/errors"
)

// WriteDraft writes a suggested ontology in the form Parse reads, with comments
// telling where each element comes from.
func WriteDraft(w io.Writer, draft *suggest.Draft) error {
	d := &drafter{}

	d.comment("", fmt.Sprintf("Draft of an ontology, from what %d documents have in common.", draft.Documents))
	d.comment("", "It only knows their structure: rename the types and relations after what they mean, remove those that are of no use, add aliases to the entities with several names.")
	d.line("")
	d.comment("", "Uncomment to add the title, authors, topics, date and links of every document.")
	if names := documentNames(draft); len(names) > 0 {
		d.comment("", fmt.Sprintf("That model declares %s too: rename it first in this file.", strings.Join(names, ", ")))
	}
	d.line("# extends: documents")

	if len(draft.Types) > 0 {
		d.line("\ntypes:")
	}
	for _, t := range draft.Types {
		d.line("  - name: %s", quote(t.Name))
		if t.SubtypeOf != "" {
			d.line("    subtype_of: %s", quote(t.SubtypeOf))
		}
	}

	d.relations("relations", draft.Relations, func(r suggest.Relation) (string, string) { return "to", r.To })
	d.relations("attributes", draft.Relations, func(r suggest.Relation) (string, string) {
		if r.To != "" {
			return "", ""
		}
		return "kind", string(r.Kind)
	})

	if len(draft.Rules) > 0 {
		d.line("\nrules:")
	}
	for i, rule := range draft.Rules {
		if i > 0 {
			d.line("")
		}
		d.rule(rule)
	}

	if len(draft.Ignored) > 0 {
		d.line("")
		d.comment("", "Left out:")
		for _, ignored := range draft.Ignored {
			d.comment("", "- "+ignored)
		}
	}

	if d.err != nil {
		return d.err
	}

	_, err := io.WriteString(w, d.b.String())

	return errors.WithStack(err)
}

type drafter struct {
	b   strings.Builder
	err error
}

func (d *drafter) line(format string, args ...any) {
	fmt.Fprintf(&d.b, format+"\n", args...)
}

// comment writes a text that may hold anything, in lines of a readable length.
func (d *drafter) comment(indent, text string) {
	text = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text)

	line := indent + "#"
	for _, word := range strings.Fields(text) {
		if len(line) > len(indent)+1 && len(line)+len(word) > 90 {
			d.line("%s", line)
			line = indent + "#"
		}
		line += " " + word
	}
	d.line("%s", line)
}

func (d *drafter) relations(title string, relations []suggest.Relation, object func(suggest.Relation) (key, value string)) {
	first := true
	for _, r := range relations {
		key, value := object(r)
		if value == "" {
			continue
		}
		if first {
			d.line("\n%s:", title)
			first = false
		}
		d.comment("  ", r.Note)
		d.line("  - {name: %s, from: %s, %s: %s}", quote(r.Name), quote(r.From), key, quote(value))
	}
}

func (d *drafter) rule(rule suggest.Rule) {
	d.comment("  ", rule.Note)
	d.line("  - name: %s", quote(rule.Name))

	if glob, ok := rule.Match.(extract.SourceGlob); ok {
		d.line("    match: {source: %s}", quote(string(glob)))
	}
	if rows, ok := rule.Each.(extract.RowScope); ok {
		d.line("    each: {rows: %s}", quoteAll(rows.Columns))
	}

	d.line("    subject: {type: %s, value: %s}", quote(rule.Subject.Type), d.selector(rule.Subject.From))
	if rule.ObservedAt != nil {
		d.line("    observed_at: %s", d.selector(rule.ObservedAt))
	}

	d.line("    facts:")
	for _, fact := range rule.Facts {
		d.line("      - {relation: %s, values: %s}", quote(fact.Relation), d.selector(fact.Values))
	}
}

// selector writes the selectors a draft uses.
func (d *drafter) selector(selector extract.Selector) string {
	fields := ""

	split, isSplit := selector.(extract.SplitSelector)
	if isSplit {
		selector = split.Selector
	}

	switch s := selector.(type) {
	case extract.MetadataSelector:
		fields = "metadata: " + quote(s.Key)
	case extract.HeadingSelector:
		fields = "heading: " + strconv.Itoa(s.Level)
	case extract.ListSelector:
		fields = "list_under: " + quoteAll(s.Titles)
	case extract.FieldSelector:
		fields = "field: " + quote(s.Name)
	case extract.PathSelector:
		fields = "source_path: " + quote(s.Pattern)
	case extract.FirstSelector:
		var among []string
		for _, candidate := range s.Selectors {
			among = append(among, d.selector(candidate))
		}
		fields = "first: [" + strings.Join(among, ", ") + "]"
	default:
		d.err = errors.Errorf("a draft cannot hold a %T", selector)
	}

	if isSplit {
		fields += ", split: " + quoteAll(split.Separators)
	}

	return "{" + fields + "}"
}

func quoteAll(texts []string) string {
	quoted := make([]string, len(texts))
	for i, text := range texts {
		quoted[i] = quote(text)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// quote writes a text as YAML, bare when nothing in it can be misread. The
// escapes of a Go string are all valid between double quotes.
func quote(text string) string {
	// The escape of a stray byte is a character in YAML.
	text = strings.ToValidUTF8(text, "\uFFFD")

	for i, r := range text {
		if !unicode.IsLetter(r) && r != '_' && (i == 0 || !unicode.IsDigit(r)) {
			return strconv.Quote(text)
		}
	}
	switch strings.ToLower(text) {
	case "", "true", "false", "yes", "no", "on", "off", "y", "n", "null":
		return strconv.Quote(text)
	}
	return text
}

// documentNames returns the names of a draft that the model of the documents
// also declares, which would refuse them.
func documentNames(draft *suggest.Draft) []string {
	schema, err := ontology.NewSchema(documents.Declarations()...)
	if err != nil {
		return nil
	}

	var names []string
	for _, t := range draft.Types {
		if schema.IsA(t.Name, t.Name) {
			names = append(names, t.Name)
		}
	}
	for _, r := range draft.Relations {
		if _, exists := schema.Relation(r.Name); exists {
			names = append(names, r.Name)
		}
	}
	return names
}

// Package suggest drafts an ontology from what the documents of a corpus have
// in common: the keys of their front matter, the lists found under the same
// heading, the columns of their tables. It uses no model, and cannot tell what a
// relation means: the draft is meant to be read, renamed and pruned.
package suggest

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/extract"
	"github.com/pkg/errors"
)

const (
	// defaultMinDocuments is the number of documents a structure must appear in.
	defaultMinDocuments = 3
	// minShare is the share of the documents of a folder below which a
	// structure is anecdotal.
	minShare = 0.05
	// commonShare is the share of the documents of a folder that must have a
	// key for it to characterize them.
	commonShare = 0.5
	// minRows is the number of rows tables with the same columns must have.
	minRows = 5
	// maxNameWords is the average number of words above which texts are
	// sentences rather than names.
	maxNameWords = 5
	// maxExamples and maxExampleLength bound the examples given in the notes.
	maxExamples      = 3
	maxExampleLength = 40
)

// Options configures a draft.
type Options struct {
	// MinDocuments is the number of documents that must share a key or a
	// heading; 0 means 3.
	MinDocuments int
	// IgnoredKeys are metadata that tell nothing of the content, such as those an
	// application attaches to every document, in any case.
	IgnoredKeys []string
}

// Survey collects the structure of documents. It is not safe for concurrent
// use.
type Survey struct {
	documents []surveyed
}

type surveyed struct {
	// folders are the segments of the path, without the name of the file.
	folders []string
	file    string
	*extract.Structure
}

// Add reads a document. Source code is ignored: it is not markdown.
func (s *Survey) Add(doc model.Document) error {
	if model.Metadata(doc)["type"] == "code" {
		return nil
	}

	structure, err := extract.ReadStructure(doc)
	if err != nil {
		return errors.WithStack(err)
	}

	// Metadata reads a key in any case, which varies between the documents of a
	// corpus.
	metadata := make(map[string][]string, len(structure.Metadata))
	for _, key := range slices.Sorted(maps.Keys(structure.Metadata)) {
		folded := strings.ToLower(key)
		if _, exists := metadata[folded]; !exists || folded == key {
			metadata[folded] = structure.Metadata[key]
		}
	}
	structure.Metadata = metadata

	d := surveyed{Structure: structure}
	if source := doc.Source(); source != nil {
		segments := strings.Split(strings.TrimPrefix(source.Path, "/"), "/")
		d.folders, d.file = segments[:len(segments)-1], segments[len(segments)-1]
	}
	s.documents = append(s.documents, d)

	return nil
}

// Draft is a suggested ontology. Its notes tell why each element is there.
type Draft struct {
	// Documents is the number of documents read.
	Documents int
	Types     []Type
	Relations []Relation
	Rules     []Rule
	// Ignored tells what was left out, and why.
	Ignored []string
}

// Type is a suggested type.
type Type struct {
	Name      string
	SubtypeOf string
}

// Relation is a suggested relation, or an attribute when To is empty.
type Relation struct {
	Name string
	From string
	To   string
	Kind ontology.Kind
	Note string
}

// Rule is a suggested rule.
type Rule struct {
	extract.Rule
	Note string
}

// Schema returns the schema of the draft.
func (d *Draft) Schema() (*ontology.Schema, error) {
	var declarations []ontology.Declaration
	for _, t := range d.Types {
		var options []ontology.TypeOption
		if t.SubtypeOf != "" {
			options = append(options, ontology.SubtypeOf(t.SubtypeOf))
		}
		declarations = append(declarations, ontology.Type(t.Name, options...))
	}
	for _, r := range d.Relations {
		if r.To != "" {
			declarations = append(declarations, ontology.Relation(r.Name, r.From, r.To))
		} else {
			declarations = append(declarations, ontology.Attribute(r.Name, r.From, r.Kind))
		}
	}

	schema, err := ontology.NewSchema(declarations...)

	return schema, errors.WithStack(err)
}

// ExtractRules returns the rules of the draft.
func (d *Draft) ExtractRules() extract.Rules {
	var rules extract.Rules
	for _, rule := range d.Rules {
		rules = append(rules, rule.Rule)
	}
	return rules
}

// Draft suggests an ontology for the documents read so far.
func (s *Survey) Draft(opts Options) *Draft {
	if opts.MinDocuments <= 0 {
		opts.MinDocuments = defaultMinDocuments
	}

	b := &builder{
		options:   opts,
		draft:     &Draft{Documents: len(s.documents)},
		relations: map[string]*relation{},
	}

	common := commonFolders(s.documents)
	for _, g := range b.groups(s.documents, common) {
		b.addGroup(g)
	}
	b.addTables(s.documents)

	return b.finish()
}

// group is a set of documents that look alike.
type group struct {
	// name is the folder they are in, empty when they share none.
	name      string
	pattern   string
	documents []surveyed
}

func commonFolders(documents []surveyed) int {
	if len(documents) == 0 {
		return 0
	}
	first := documents[0].folders
	common := len(first)
	for _, d := range documents[1:] {
		i := 0
		for i < common && i < len(d.folders) && d.folders[i] == first[i] {
			i++
		}
		common = i
	}
	return common
}

// groups splits the documents of a folder when those of a subfolder have mostly
// other metadata than the rest.
func (b *builder) groups(documents []surveyed, depth int) []group {
	var direct []surveyed
	children := map[string][]surveyed{}
	for _, d := range documents {
		if len(d.folders) > depth {
			children[d.folders[depth]] = append(children[d.folders[depth]], d)
		} else {
			direct = append(direct, d)
		}
	}

	split := false
	for name, child := range children {
		// Compared with the others only: a large folder would look like any set
		// it is part of.
		others := slices.DeleteFunc(slices.Clone(documents), func(d surveyed) bool {
			return len(d.folders) > depth && d.folders[depth] == name
		})
		if min(len(child), len(others)) >= b.options.MinDocuments && !alike(b.commonKeys(others), b.commonKeys(child)) {
			split = true
			break
		}
	}

	if !split {
		return []group{newGroup(documents, depth, true)}
	}

	var groups []group
	if len(direct) > 0 {
		groups = append(groups, newGroup(direct, depth, false))
	}
	for _, name := range slices.Sorted(maps.Keys(children)) {
		groups = append(groups, b.groups(children[name], depth+1)...)
	}

	return groups
}

// alike reports whether two sets of keys have at least half of them in common.
func alike(a, b map[string]bool) bool {
	common := 0
	for key := range a {
		if b[key] {
			common++
		}
	}
	return 2*common >= len(a)+len(b)-common
}

func (b *builder) commonKeys(documents []surveyed) map[string]bool {
	counts := map[string]int{}
	for _, d := range documents {
		for key := range d.Metadata {
			if !b.ignores(key) {
				counts[key]++
			}
		}
	}

	keys := map[string]bool{}
	for key, count := range counts {
		if float64(count) >= commonShare*float64(len(documents)) {
			keys[key] = true
		}
	}

	return keys
}

func newGroup(documents []surveyed, depth int, recursive bool) group {
	g := group{documents: documents}

	// Without a folder nor subfolders of their own, they are all the documents.
	if len(documents) > 0 && (depth > 0 || !recursive) {
		folders := documents[0].folders[:depth]

		// Two levels are enough to tell folders apart, and survive a move of the
		// corpus.
		var pattern []string
		if depth > 0 {
			g.name = folders[depth-1]
		} else {
			// A leading slash: those at the root only.
			pattern = append(pattern, "")
		}
		for _, folder := range folders[max(0, depth-2):] {
			pattern = append(pattern, escapeGlob(folder))
		}
		if recursive {
			pattern = append(pattern, "**")
		}

		extension := path.Ext(documents[0].file)
		for _, d := range documents {
			if path.Ext(d.file) != extension {
				extension = ""
			}
		}
		g.pattern = strings.Join(append(pattern, "*"+escapeGlob(extension)), "/")
	}

	return g
}

var globCharacters = regexp.MustCompile(`[*?\[\\]`)

func escapeGlob(segment string) string {
	return globCharacters.ReplaceAllString(segment, `\$0`)
}

// relation gathers what the whole corpus says of a relation, for the documents
// of all folders to agree on what it holds.
type relation struct {
	name string
	// title is the key, heading or column it comes from.
	title string
	// from are the types of its subjects.
	from   []string
	values []string
	// lists tells whether a document gave several values.
	lists     bool
	documents int
}

type builder struct {
	options Options
	draft   *Draft

	relations map[string]*relation
	// order keeps the relations as they were found.
	order    []string
	subjects []string
	pending  []pendingRule
}

type pendingRule struct {
	Rule
	facts []pendingFact
}

type pendingFact struct {
	relation string
	selector extract.Selector
}

func (b *builder) ignores(key string) bool {
	return key == "source" || strings.HasPrefix(key, model.ReservedMetadataPrefix) ||
		slices.ContainsFunc(b.options.IgnoredKeys, func(ignored string) bool { return strings.EqualFold(ignored, key) })
}

func (b *builder) ignore(format string, args ...any) {
	if line := fmt.Sprintf(format, args...); !slices.Contains(b.draft.Ignored, line) {
		b.draft.Ignored = append(b.draft.Ignored, line)
	}
}

// observe records the values a relation has in a document.
func (b *builder) observe(title, from string, documents [][]string) string {
	name := relationName(title)
	r := b.relations[name]
	if r == nil {
		r = &relation{name: name, title: title}
		b.relations[name] = r
		b.order = append(b.order, name)
	}
	if !slices.Contains(r.from, from) {
		r.from = append(r.from, from)
	}
	for _, values := range documents {
		r.values = append(r.values, values...)
		r.lists = r.lists || len(values) > 1
	}
	r.documents += len(documents)

	return name
}

func (b *builder) subject(name string) string {
	typeName := typeName(name)
	if !slices.Contains(b.subjects, typeName) {
		b.subjects = append(b.subjects, typeName)
	}
	return typeName
}

func (b *builder) addGroup(g group) {
	threshold := max(b.options.MinDocuments, int(math.Ceil(minShare*float64(len(g.documents)))))

	values := map[string][][]string{}
	lists := map[string][][]string{}
	listTitles := map[string]string{}

	for _, d := range g.documents {
		for key, texts := range d.Metadata {
			if !b.ignores(key) && ontology.Slug(key) != "" {
				values[key] = append(values[key], texts)
			}
		}

		inDocument := map[string][]string{}
		for _, list := range d.Lists {
			slug := ontology.Slug(list.Title)
			inDocument[slug] = append(inDocument[slug], list.Items...)
			if listTitles[slug] == "" {
				listTitles[slug] = list.Title
			}
		}
		for slug, items := range inDocument {
			lists[slug] = append(lists[slug], items)
		}
	}

	name := cmp.Or(g.name, "Page")
	rule := pendingRule{Rule: Rule{Rule: extract.Rule{Name: name}}}
	from := typeName(name)

	subject, unnamed, namesakes := subjectSelector(g.documents, values)

	for _, key := range sortedByCount(values) {
		documents := values[key]
		switch {
		case slices.Contains(nameKeys, key):
		case len(documents) < threshold:
		case key == "date" && allTexts(documents, isDate):
			rule.ObservedAt = extract.Metadata(key)
		default:
			rule.facts = append(rule.facts, pendingFact{b.observe(key, from, documents), extract.Metadata(key)})
		}
	}

	for _, slug := range sortedByCount(lists) {
		documents := lists[slug]
		if len(documents) < threshold {
			continue
		}

		var selector extract.Selector = extract.ListUnder(listTitles[slug])
		if commaSeparated(documents) {
			selector = extract.Split(selector, ",")
			for i, items := range documents {
				var pieces []string
				for _, item := range items {
					for piece := range strings.SplitSeq(item, ",") {
						pieces = append(pieces, strings.TrimSpace(piece))
					}
				}
				documents[i] = pieces
			}
		}
		rule.facts = append(rule.facts, pendingFact{b.observe(listTitles[slug], from, documents), selector})
	}

	if len(rule.facts) == 0 {
		return
	}

	if g.pattern != "" {
		rule.Match = extract.SourceGlob(g.pattern)
	}
	rule.Subject = extract.Entity(b.subject(name), subject)
	rule.Note = count(len(g.documents), "document") + "."
	if unnamed > 0 {
		rule.Note += fmt.Sprintf(" %d have no title: they are named after their file.", unnamed)
	}
	if namesakes > 0 {
		rule.Note += fmt.Sprintf(" Beware: %d share their name with another, and would be a single %s.", namesakes, from)
	}
	b.pending = append(b.pending, rule)
}

// nameKeys are the metadata naming what a document describes, by order of
// preference.
var nameKeys = []string{"title", "titre", "name", "nom"}

// fileNamePattern selects the name of a file without its extension.
const fileNamePattern = `([^/]+?)(?:\.[^./]*)?$`

// subjectSelector chooses how to name what the documents describe. It returns
// the number of those named after their file, and of those sharing a name.
func subjectSelector(documents []surveyed, metadata map[string][][]string) (selector extract.Selector, unnamed, namesakes int) {
	var titleKeys []string
	for _, name := range nameKeys {
		if len(metadata[name]) > 0 {
			titleKeys = append(titleKeys, name)
		}
	}

	names := map[string]int{}
	fromHeading := false
	for _, d := range documents {
		name := ""
		for _, key := range titleKeys {
			if texts := d.Metadata[key]; name == "" && len(texts) > 0 {
				name = texts[0]
			}
		}
		if name == "" && d.Title != "" {
			name, fromHeading = d.Title, true
		}
		if name == "" {
			unnamed++
			continue
		}
		names[ontology.Slug(name)]++
	}
	for _, count := range names {
		if count > 1 {
			namesakes += count
		}
	}

	var candidates []extract.Selector
	for _, key := range titleKeys {
		candidates = append(candidates, extract.Metadata(key))
	}
	if fromHeading {
		candidates = append(candidates, extract.Heading(1))
	}
	if unnamed > 0 {
		candidates = append(candidates, extract.SourcePath(fileNamePattern))
	}
	if len(candidates) == 1 {
		return candidates[0], unnamed, namesakes
	}

	return extract.First(candidates...), unnamed, namesakes
}

// addTables suggests a rule for each set of columns, whose first one names the
// subject.
func (b *builder) addTables(documents []surveyed) {
	type tables struct {
		columns   []string
		rows      [][]string
		documents int
	}

	found := map[string]*tables{}
	var order []string

	for _, d := range documents {
		seen := map[string]bool{}
		for _, table := range d.Tables {
			var slugs []string
			for _, column := range table.Columns {
				slugs = append(slugs, ontology.Slug(column))
			}
			// Without distinct titles, cells cannot be told apart.
			distinct := slices.Clone(slugs)
			slices.Sort(distinct)
			if len(slugs) < 2 || slices.Contains(slugs, "") || len(slices.Compact(distinct)) < len(slugs) {
				continue
			}

			key := strings.Join(slugs, "\x00")
			if found[key] == nil {
				found[key] = &tables{columns: table.Columns}
				order = append(order, key)
			}
			found[key].rows = append(found[key].rows, table.Rows...)
			if !seen[key] {
				seen[key] = true
				found[key].documents++
			}
		}
	}

	for _, key := range order {
		table := found[key]
		if len(table.rows) < minRows {
			continue
		}

		subject := table.columns[0]
		if sentences(column(table.rows, 0)) {
			b.ignore("table %s: its first column holds sentences, not names", strings.Join(table.columns, " | "))
			continue
		}

		rule := pendingRule{Rule: Rule{
			Rule: extract.Rule{
				Name:    strings.Join(table.columns, " | "),
				Each:    extract.Rows(table.columns...),
				Subject: extract.Entity(b.subject(subject), extract.Field(subject)),
			},
			Note: fmt.Sprintf("%s in %s.", count(len(table.rows), "row"), count(table.documents, "document")),
		}}

		for i, title := range table.columns[1:] {
			var cells [][]string
			for _, cell := range column(table.rows, i+1) {
				cells = append(cells, []string{cell})
			}
			if len(cells) > 0 {
				rule.facts = append(rule.facts, pendingFact{b.observe(title, typeName(subject), cells), extract.Field(title)})
			}
		}

		b.pending = append(b.pending, rule)
	}
}

// column returns the cells of a column that hold more than punctuation.
func column(rows [][]string, index int) []string {
	var cells []string
	for _, row := range rows {
		if index < len(row) && ontology.Slug(row[index]) != "" {
			cells = append(cells, row[index])
		}
	}
	return cells
}

// finish decides what each relation holds, then declares what the rules use.
func (b *builder) finish() *Draft {
	kinds := map[string]ontology.Kind{}
	for _, name := range b.order {
		if kind, reason := classify(b.relations[name]); reason != "" {
			b.ignore("%s: %s", b.relations[name].title, reason)
		} else {
			kinds[name] = kind
		}
	}

	used := map[string]bool{}
	for _, pending := range b.pending {
		for _, fact := range pending.facts {
			if _, kept := kinds[fact.relation]; kept {
				pending.Facts = append(pending.Facts, extract.FactRule{Relation: fact.relation, Values: fact.selector})
			}
		}
		if len(pending.Facts) > 0 {
			used[pending.Subject.Type] = true
			b.draft.Rules = append(b.draft.Rules, pending.Rule)
		}
	}

	var objects []string
	base := ""
	for _, name := range b.order {
		kind, kept := kinds[name]
		if !kept {
			continue
		}

		r := b.relations[name]
		from := r.from[0]
		if len(r.from) > 1 {
			if base == "" {
				base = b.baseType()
			}
			from = base
		}

		suggested := Relation{Name: name, From: from, Kind: kind, Note: r.note()}
		if kind == ontology.KindEntity {
			suggested.To = typeName(r.title)
			objects = append(objects, suggested.To)
		}
		b.draft.Relations = append(b.draft.Relations, suggested)
	}

	if base != "" {
		b.draft.Types = append(b.draft.Types, Type{Name: base})
	}
	declared := map[string]bool{}
	for _, name := range b.subjects {
		if used[name] {
			declared[name] = true
			b.draft.Types = append(b.draft.Types, Type{Name: name, SubtypeOf: base})
		}
	}
	for _, name := range objects {
		if !declared[name] {
			declared[name] = true
			b.draft.Types = append(b.draft.Types, Type{Name: name})
		}
	}

	return b.draft
}

// baseType names the parent of the subjects, when they share relations.
func (b *builder) baseType() string {
	name := "Entry"
	taken := func() bool {
		return slices.Contains(b.subjects, name) || slices.ContainsFunc(b.order, func(r string) bool { return typeName(b.relations[r].title) == name })
	}
	for taken() {
		name = "Any" + name
	}
	return name
}

func (r *relation) note() string {
	var examples []string
	for _, value := range r.values {
		if len(examples) == maxExamples {
			break
		}
		if runes := []rune(value); len(runes) > maxExampleLength {
			value = string(runes[:maxExampleLength]) + "…"
		}
		if example := strconv.Quote(value); !slices.Contains(examples, example) {
			examples = append(examples, example)
		}
	}
	return fmt.Sprintf("From %q, %d times. Examples: %s.", r.title, r.documents, strings.Join(examples, ", "))
}

var (
	urlPattern   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://\S+$`)
	imagePattern = regexp.MustCompile(`(?i)^\S+\.(png|jpe?g|gif|svg|webp|avif|ico)$`)
)

// classify returns the kind of a relation, or why it is not worth one.
func classify(r *relation) (ontology.Kind, string) {
	distinct := map[string]bool{}
	first := ""
	for _, value := range r.values {
		if slug := ontology.Slug(value); slug != "" {
			if len(distinct) == 0 {
				first = value
			}
			distinct[slug] = true
		}
	}

	most := func(is func(string) bool) bool {
		count := 0
		for _, value := range r.values {
			if is(value) {
				count++
			}
		}
		return 2*count > len(r.values)
	}
	all := func(is func(string) bool) bool {
		return !slices.ContainsFunc(r.values, func(v string) bool { return !is(v) })
	}

	switch {
	case len(distinct) == 0:
		return "", "no value"
	case len(distinct) == 1:
		return "", fmt.Sprintf("always %q", first)
	case all(isBool):
		return ontology.KindBool, ""
	case all(isYear):
		return ontology.KindDate, ""
	case all(isNumber):
		return ontology.KindNumber, ""
	case all(isDate):
		return ontology.KindDate, ""
	case most(imagePattern.MatchString):
		return "", "images"
	case most(urlPattern.MatchString):
		return ontology.KindText, ""
	case sentences(r.values):
		return "", "sentences, not names"
	case r.lists || float64(len(distinct)) <= 0.8*float64(len(r.values)):
		return ontology.KindEntity, ""
	default:
		return ontology.KindText, ""
	}
}

func count(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

func sentences(values []string) bool {
	words := 0
	for _, value := range values {
		words += len(strings.Fields(value))
	}
	return words > maxNameWords*len(values)
}

func allTexts(documents [][]string, is func(string) bool) bool {
	return !slices.ContainsFunc(documents, func(texts []string) bool {
		return slices.ContainsFunc(texts, func(text string) bool { return !is(text) })
	})
}

func isBool(text string) bool {
	return text == "true" || text == "false"
}

func isNumber(text string) bool {
	number, err := strconv.ParseFloat(text, 64)
	return err == nil && !math.IsInf(number, 0) && !math.IsNaN(number)
}

// isYear accepts the years of living memory only: a date is more likely than an
// amount when all values are among them.
func isYear(text string) bool {
	year, err := strconv.Atoi(text)
	return err == nil && len(text) == 4 && year >= 1900 && year < 2100
}

func isDate(text string) bool {
	_, err := ontology.ParseDate(text)
	return err == nil
}

// commaSeparated reports whether the items of lists are themselves lists.
func commaSeparated(documents [][]string) bool {
	items, separated := 0, 0
	for _, texts := range documents {
		for _, text := range texts {
			items++
			if strings.Contains(text, ",") {
				separated++
			}
		}
	}
	return separated > 0 && 4*separated >= items
}

func sortedByCount(values map[string][][]string) []string {
	return slices.SortedFunc(maps.Keys(values), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(values[b]), len(values[a])), cmp.Compare(a, b))
	})
}

// symbols spells the symbols that Slug keeps and identifiers refuse: "C", "C++"
// and "C#" are different columns. A "#" that follows a space, as in "Ticket #",
// stands for "number" and is dropped.
var symbols = strings.NewReplacer("-#", "-", "+", "-plus", "#", "-sharp")

// titleWords returns the words of a title.
func titleWords(title string) []string {
	return strings.Split(symbols.Replace(ontology.Slug(title)), "-")
}

// relationName turns a title into an identifier. It avoids the fields every
// entity has, which would hide the relation in a query.
func relationName(title string) string {
	name := identifier(titleWords(title), "_")
	switch name {
	case "id", "name", "type":
		return name + "_value"
	}
	return name
}

func typeName(title string) string {
	words := titleWords(title)
	for i, word := range words {
		runes := []rune(word)
		if len(runes) > 0 {
			words[i] = string(unicode.ToUpper(runes[0])) + string(runes[1:])
		}
	}
	return identifier(words, "")
}

// identifier joins words in a name the schema accepts: a letter or an
// underscore, then letters, digits and underscores.
func identifier(words []string, separator string) string {
	words = strings.FieldsFunc(strings.Join(words, " "), func(r rune) bool {
		return r != '_' && !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	name := strings.Join(words, separator)

	if first := []rune(name); len(first) == 0 || unicode.IsNumber(first[0]) {
		name = "_" + name
	}

	return name
}

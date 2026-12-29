// Package yamlconfig reads an ontology and its extraction rules from YAML, for
// the programs that are configured rather than written, as the amoxtli command
// is. It only builds what the ontology and extract packages offer in Go.
package yamlconfig

import (
	"bytes"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/bornholm/amoxtli/index/filterexpr"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/bornholm/amoxtli/ontology/documents"
	"github.com/bornholm/amoxtli/ontology/extract"
	"github.com/pkg/errors"
	"gopkg.in/yaml.v3"
)

// Config is an ontology with what reads its facts.
type Config struct {
	Schema *ontology.Schema
	// Extractors are those of the models the file extends, then its rules.
	Extractors []ontology.Extractor
	// Rules are those of the file alone.
	Rules extract.Rules
}

// Option configures Parse.
type Option func(p *parser)

// WithModel names a model that a file may extend: what it declares, and what
// reads its facts. It replaces the one with the same name. "documents" is always
// there, see ontology/documents.
func WithModel(name string, declarations []ontology.Declaration, extractors ...ontology.Extractor) Option {
	return func(p *parser) {
		p.models[name] = model{declarations, extractors}
	}
}

type parser struct {
	models map[string]model
}

type model struct {
	declarations []ontology.Declaration
	extractors   []ontology.Extractor
}

// names is one name or a list.
type names []string

// UnmarshalYAML implements yaml.Unmarshaler.
func (n *names) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.SequenceNode {
		return node.Decode((*[]string)(n))
	}
	var name string
	if err := node.Decode(&name); err != nil {
		return err
	}
	if name != "" {
		*n = names{name}
	}
	return nil
}

type document struct {
	Extends    names             `yaml:"extends"`
	Types      []typeConfig      `yaml:"types"`
	Relations  []relationConfig  `yaml:"relations"`
	Attributes []attributeConfig `yaml:"attributes"`
	Rules      []ruleConfig      `yaml:"rules"`
}

type typeConfig struct {
	Name      string         `yaml:"name"`
	SubtypeOf string         `yaml:"subtype_of"`
	Closed    bool           `yaml:"closed"`
	Entities  []entityConfig `yaml:"entities"`
}

type entityConfig struct {
	ID      string   `yaml:"id"`
	Label   string   `yaml:"label"`
	Aliases []string `yaml:"aliases"`
}

type relationConfig struct {
	Name         string `yaml:"name"`
	From         string `yaml:"from"`
	To           string `yaml:"to"`
	SingleValued bool   `yaml:"single_valued"`
}

type attributeConfig struct {
	Name         string `yaml:"name"`
	From         string `yaml:"from"`
	Kind         string `yaml:"kind"`
	SingleValued bool   `yaml:"single_valued"`
}

type ruleConfig struct {
	Name        string          `yaml:"name"`
	Match       matchConfig     `yaml:"match"`
	Each        *eachConfig     `yaml:"each"`
	Subject     subjectConfig   `yaml:"subject"`
	Facts       []factConfig    `yaml:"facts"`
	ObservedAt  *selectorConfig `yaml:"observed_at"`
	DateLayouts []string        `yaml:"date_layouts"`
}

type matchConfig struct {
	Source string   `yaml:"source"`
	Where  []string `yaml:"where"`
}

type eachConfig struct {
	Rows    []string `yaml:"rows"`
	Matches string   `yaml:"matches"`
}

type subjectConfig struct {
	Type  string          `yaml:"type"`
	Value *selectorConfig `yaml:"value"`
}

type factConfig struct {
	Relation     string          `yaml:"relation"`
	Values       *selectorConfig `yaml:"values"`
	From         *selectorConfig `yaml:"from"`
	To           *selectorConfig `yaml:"to"`
	Ongoing      bool            `yaml:"ongoing"`
	OngoingTexts []string        `yaml:"ongoing_texts"`
}

// selectorConfig holds one selector, that Split may cut in pieces.
type selectorConfig struct {
	Metadata   string            `yaml:"metadata"`
	Heading    int               `yaml:"heading"`
	ListUnder  []string          `yaml:"list_under"`
	Field      string            `yaml:"field"`
	SourcePath string            `yaml:"source_path"`
	Source     bool              `yaml:"source"`
	Links      bool              `yaml:"links"`
	Const      []string          `yaml:"const"`
	First      []*selectorConfig `yaml:"first"`

	Split []string `yaml:"split"`
}

// Parse reads and checks a configuration. Unknown keys are refused, to catch
// typing mistakes.
func Parse(r io.Reader, opts ...Option) (*Config, error) {
	p := &parser{models: map[string]model{}}
	WithModel("documents", documents.Declarations(), documents.Rules())(p)
	for _, opt := range opts {
		opt(p)
	}

	data, err := io.ReadAll(r)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var doc document

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, errors.WithStack(err)
	}

	schema, err := p.schema(doc)
	if err != nil {
		return nil, err
	}

	config := &Config{Schema: schema}
	for _, name := range doc.Extends {
		config.Extractors = append(config.Extractors, p.models[name].extractors...)
	}

	for i, rule := range doc.Rules {
		built, err := rule.build()
		if err != nil {
			return nil, errors.Wrapf(err, "rule %d %q", i+1, rule.Name)
		}
		config.Rules = append(config.Rules, built)
	}

	if err := config.Rules.Validate(schema); err != nil {
		return nil, errors.WithStack(err)
	}
	if len(config.Rules) > 0 {
		config.Extractors = append(config.Extractors, config.Rules)
	}

	return config, nil
}

func (p *parser) schema(d document) (*ontology.Schema, error) {
	var declarations []ontology.Declaration

	for i, name := range d.Extends {
		extended, exists := p.models[name]
		if !exists {
			known := slices.Sorted(maps.Keys(p.models))
			return nil, errors.Wrapf(ontology.ErrInvalidSchema, "extends: unknown model %q (known: %s)", name, strings.Join(known, ", "))
		}
		if slices.Contains(d.Extends[:i], name) {
			return nil, errors.Wrapf(ontology.ErrInvalidSchema, "extends: model %q is given twice", name)
		}
		declarations = append(declarations, extended.declarations...)
	}

	for _, t := range d.Types {
		var options []ontology.TypeOption
		if t.SubtypeOf != "" {
			options = append(options, ontology.SubtypeOf(t.SubtypeOf))
		}
		if len(t.Entities) > 0 {
			entities := make([]ontology.Entity, len(t.Entities))
			for i, e := range t.Entities {
				entities[i] = ontology.Entity{ID: e.ID, Label: e.Label, Aliases: e.Aliases}
			}
			options = append(options, ontology.WithEntities(entities...))
		}
		if t.Closed {
			options = append(options, ontology.Closed())
		}
		declarations = append(declarations, ontology.Type(t.Name, options...))
	}

	valued := func(single bool) []ontology.RelationOption {
		if single {
			return []ontology.RelationOption{ontology.SingleValued()}
		}
		return nil
	}

	for _, r := range d.Relations {
		declarations = append(declarations, ontology.Relation(r.Name, r.From, r.To, valued(r.SingleValued)...))
	}
	for _, a := range d.Attributes {
		if ontology.Kind(a.Kind) == ontology.KindEntity {
			return nil, errors.Wrapf(ontology.ErrInvalidSchema, "attribute %q: declare it among the relations", a.Name)
		}
		declarations = append(declarations, ontology.Attribute(a.Name, a.From, ontology.Kind(a.Kind), valued(a.SingleValued)...))
	}

	schema, err := ontology.NewSchema(declarations...)

	return schema, errors.WithStack(err)
}

func (c ruleConfig) build() (extract.Rule, error) {
	rule := extract.Rule{Name: c.Name, DateLayouts: c.DateLayouts}

	var matchers []extract.Matcher
	if c.Match.Source != "" {
		matchers = append(matchers, extract.SourceGlob(c.Match.Source))
	}
	if len(c.Match.Where) > 0 {
		conditions, err := filterexpr.ParseFilters(c.Match.Where)
		if err != nil {
			return rule, errors.Wrap(err, "match.where")
		}
		matchers = append(matchers, extract.Where(conditions...))
	}
	switch len(matchers) {
	case 0:
	case 1:
		rule.Match = matchers[0]
	default:
		rule.Match = extract.All(matchers...)
	}

	if c.Each != nil {
		switch {
		case (len(c.Each.Rows) > 0) == (c.Each.Matches != ""):
			return rule, errors.Wrap(extract.ErrInvalidRule, "each: expected either rows or matches")
		case c.Each.Matches != "":
			rule.Each = extract.Matches(c.Each.Matches)
		default:
			rule.Each = extract.Rows(c.Each.Rows...)
		}
	}

	var err error
	if rule.Subject.From, err = c.Subject.Value.build("subject.value"); err != nil {
		return rule, err
	}
	rule.Subject.Type = c.Subject.Type

	if rule.ObservedAt, err = c.ObservedAt.build("observed_at"); err != nil {
		return rule, err
	}

	for _, f := range c.Facts {
		fact := extract.FactRule{Relation: f.Relation, Ongoing: f.Ongoing, OngoingTexts: f.OngoingTexts}
		if fact.Values, err = f.Values.build(f.Relation + ".values"); err != nil {
			return rule, err
		}
		if fact.From, err = f.From.build(f.Relation + ".from"); err != nil {
			return rule, err
		}
		if fact.To, err = f.To.build(f.Relation + ".to"); err != nil {
			return rule, err
		}
		rule.Facts = append(rule.Facts, fact)
	}

	return rule, nil
}

// build returns the selector, nil when the key is absent.
func (c *selectorConfig) build(key string) (extract.Selector, error) {
	if c == nil {
		return nil, nil
	}

	var selectors []extract.Selector

	if c.Metadata != "" {
		selectors = append(selectors, extract.Metadata(c.Metadata))
	}
	if c.Heading != 0 {
		selectors = append(selectors, extract.Heading(c.Heading))
	}
	if len(c.ListUnder) > 0 {
		selectors = append(selectors, extract.ListUnder(c.ListUnder...))
	}
	if c.Field != "" {
		selectors = append(selectors, extract.Field(c.Field))
	}
	if c.SourcePath != "" {
		selectors = append(selectors, extract.SourcePath(c.SourcePath))
	}
	if c.Source {
		selectors = append(selectors, extract.Source())
	}
	if c.Links {
		selectors = append(selectors, extract.Links())
	}
	if len(c.Const) > 0 {
		selectors = append(selectors, extract.Const(c.Const...))
	}
	if len(c.First) > 0 {
		var among []extract.Selector
		for _, candidate := range c.First {
			selector, err := candidate.build(key + ".first")
			if err != nil {
				return nil, err
			}
			among = append(among, selector)
		}
		selectors = append(selectors, extract.First(among...))
	}

	if len(selectors) != 1 {
		return nil, errors.Wrapf(extract.ErrInvalidRule, "%s: expected one of metadata, heading, list_under, field, source_path, source, links, const or first, got %d", key, len(selectors))
	}

	if len(c.Split) > 0 {
		return extract.Split(selectors[0], c.Split...), nil
	}

	return selectors[0], nil
}

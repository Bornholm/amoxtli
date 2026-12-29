// Package extract provides rule-based ontology extractors: they read facts from
// what documents make explicit — metadata, headings, lists, tables, phrasings.
//
// A Rule is plain data. It is written in Go, but nothing in it is a function,
// so that a rule can also be built from a configuration, listed or exported.
// Selector, Scope and Matcher are interfaces: an application adds its own when
// the provided ones do not fit.
//
// Rules read documents as markdown, which is what the converters produce.
// Titles, columns and fields are compared as ontology.Slug does, so ignoring
// case and accents.
package extract

import (
	"context"
	"slices"
	"strconv"

	"github.com/bornholm/amoxtli/model"
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

// ErrInvalidRule is returned for a rule that cannot work with a schema,
// whatever the document. Wrapped errors match it with errors.Is.
var ErrInvalidRule = errors.New("invalid rule")

// Rule reads the facts of the documents it matches.
type Rule struct {
	// Name identifies the rule in the issues it reports.
	Name string
	// Match selects the documents, all of them when nil.
	Match Matcher
	// Each splits a document in records, the rows of a table for instance, and
	// applies the rule to each. When nil, the document is a single record.
	Each Scope
	// Subject is the entity the facts are about.
	Subject EntityRule
	Facts   []FactRule
	// ObservedAt gives the date of the document. When nil, or when it finds
	// nothing, the date is unknown: that of the indexing never replaces it.
	ObservedAt Selector
	// DateLayouts are the layouts of the time package accepted for dates, on
	// top of ISO 8601. There is no default: 03/04/2024 is not the same day
	// everywhere.
	DateLayouts []string
}

// EntityRule reads an entity.
type EntityRule struct {
	Type string
	From Selector
}

// Entity returns the rule reading an entity of a type.
func Entity(typeName string, from Selector) EntityRule {
	return EntityRule{Type: typeName, From: from}
}

// FactRule reads the facts of a relation, one for each value.
type FactRule struct {
	Relation string
	Values   Selector
	// From and To give the period of the facts. When nil, or when they find
	// nothing, the bound is unknown.
	From Selector
	To   Selector
	// Ongoing says that a fact without an end had not ended yet when it was
	// stated, rather than that its end is unknown.
	Ongoing bool
	// OngoingTexts are the texts that say so in place of an end: "present",
	// "in progress".
	OngoingTexts []string
}

// Rules are rules applied together, reading each document once.
type Rules []Rule

var (
	_ ontology.Extractor = Rule{}
	_ ontology.Extractor = Rules{}
)

// Validate reports what prevents the rule from working with a schema.
func (r Rule) Validate(schema *ontology.Schema) error {
	if err := r.validate(schema); err != nil {
		return errors.Wrapf(err, "rule %q", r.Name)
	}
	return nil
}

func (r Rule) validate(schema *ontology.Schema) error {
	if !schema.IsA(r.Subject.Type, r.Subject.Type) {
		return errors.Wrapf(ErrInvalidRule, "unknown subject type %q", r.Subject.Type)
	}
	if r.Subject.From == nil {
		return errors.Wrap(ErrInvalidRule, "no selector for the subject")
	}

	parts := []any{r.Match, r.Each, r.Subject.From, r.ObservedAt}

	for _, fact := range r.Facts {
		relation, exists := schema.Relation(fact.Relation)
		if !exists {
			return errors.Wrapf(ErrInvalidRule, "unknown relation %q", fact.Relation)
		}
		if !schema.IsA(r.Subject.Type, relation.From) {
			return errors.Wrapf(ErrInvalidRule, "the subjects of %q are of type %q, not %q", fact.Relation, relation.From, r.Subject.Type)
		}
		if fact.Values == nil {
			return errors.Wrapf(ErrInvalidRule, "no selector for the values of %q", fact.Relation)
		}
		parts = append(parts, fact.Values, fact.From, fact.To)
	}

	for _, layout := range r.DateLayouts {
		if err := ontology.ValidateDateLayout(layout); err != nil {
			return errors.Wrap(ErrInvalidRule, err.Error())
		}
	}

	for _, part := range parts {
		if err := validatePart(part); err != nil {
			return errors.WithStack(err)
		}
	}

	return nil
}

// Validator is implemented by the matchers, scopes and selectors that may be
// misconfigured.
type Validator interface {
	Validate() error
}

func validatePart(part any) error {
	validator, ok := part.(Validator)
	if !ok {
		return nil
	}
	if err := validator.Validate(); err != nil {
		return errors.Wrap(ErrInvalidRule, err.Error())
	}
	return nil
}

// Extract implements ontology.Extractor.
func (r Rule) Extract(ctx context.Context, schema *ontology.Schema, doc model.Document, emit func(ontology.Fact) error) error {
	return Rules{r}.Extract(ctx, schema, doc, emit)
}

// Validate reports the first rule that cannot work with a schema.
func (r Rules) Validate(schema *ontology.Schema) error {
	for _, rule := range r {
		if err := rule.Validate(schema); err != nil {
			return err
		}
	}
	return nil
}

// Extract implements ontology.Extractor.
func (r Rules) Extract(ctx context.Context, schema *ontology.Schema, doc model.Document, emit func(ontology.Fact) error) error {
	// An invalid rule fails every document rather than those it would match:
	// the mistake shows on the first one.
	if err := r.Validate(schema); err != nil {
		return err
	}

	view := &Document{Document: doc}

	var issues ontology.Issues

	for _, rule := range r {
		if rule.Match != nil && !rule.Match.Match(doc) {
			continue
		}

		run := &run{Rule: rule, ctx: ctx, schema: schema, doc: view, emit: emit}
		if err := run.execute(); err != nil {
			return errors.Wrapf(err, "rule %q", rule.Name)
		}

		issues = append(issues, run.issues...)
	}

	if len(issues) > 0 {
		return issues
	}

	return nil
}

// run applies a rule to a document.
type run struct {
	Rule
	ctx    context.Context
	schema *ontology.Schema
	doc    *Document
	emit   func(ontology.Fact) error
	issues ontology.Issues
}

func (r *run) execute() error {
	records := []*Record{{document: r.doc}}

	if r.Each != nil {
		var err error
		if records, err = r.Each.Records(r.doc); err != nil {
			return errors.WithStack(err)
		}
	}

	for _, record := range records {
		if err := r.ctx.Err(); err != nil {
			return errors.WithStack(err)
		}
		if err := r.record(record); err != nil {
			return err
		}
	}

	return nil
}

func (r *run) record(record *Record) error {
	mentions, err := r.Subject.From.Select(record)
	if err != nil {
		return errors.WithStack(err)
	}
	if len(mentions) == 0 {
		r.report(record, Match{}, errors.Errorf("no %s found to be the subject", r.Subject.Type))
		return nil
	}

	observedAt, err := r.date(record, r.ObservedAt)
	if err != nil {
		return err
	}

	for _, mention := range mentions {
		subject, err := r.schema.Resolve(r.ctx, r.Subject.Type, mention.Text)
		if errors.Is(err, ontology.ErrUnknownEntity) {
			r.report(record, mention, err)
			continue
		}
		if err != nil {
			return errors.WithStack(err)
		}

		for _, rule := range r.Facts {
			if err := r.facts(record, rule, subject, observedAt); err != nil {
				return err
			}
		}
	}

	return nil
}

func (r *run) facts(record *Record, rule FactRule, subject ontology.EntityRef, observedAt ontology.Date) error {
	values, err := rule.Values.Select(record)
	if err != nil {
		return errors.WithStack(err)
	}
	if len(values) == 0 {
		return nil
	}

	period, err := r.period(record, rule)
	if err != nil {
		return err
	}

	relation, _ := r.schema.Relation(rule.Relation)

	for _, value := range values {
		// A "-" in a cell means that there is nothing, see first.
		if relation.Kind != ontology.KindText && ontology.Slug(value.Text) == "" {
			continue
		}

		object, err := r.value(relation, value.Text)
		if errors.Is(err, errUnreadable) || errors.Is(err, ontology.ErrUnknownEntity) {
			r.report(record, value, errors.Wrapf(err, "relation %q", rule.Relation))
			continue
		}
		if err != nil {
			return errors.WithStack(err)
		}

		if err := r.emit(ontology.Fact{
			Subject:    subject,
			Relation:   rule.Relation,
			Object:     object,
			Valid:      period,
			ObservedAt: observedAt,
			Evidence:   r.evidence(record, value),
		}); err != nil {
			return err
		}
	}

	return nil
}

func (r *run) period(record *Record, rule FactRule) (ontology.Period, error) {
	from, err := r.date(record, rule.From)
	if err != nil {
		return ontology.Period{}, err
	}

	period := ontology.Period{From: from}

	end, found, err := first(record, rule.To)
	if err != nil {
		return ontology.Period{}, err
	}

	if !found {
		period.Ongoing = rule.Ongoing
		return period, nil
	}

	isEnd := func(text string) bool { return ontology.Slug(text) == ontology.Slug(end.Text) }
	if slices.ContainsFunc(rule.OngoingTexts, isEnd) {
		period.Ongoing = true
		return period, nil
	}

	// An unreadable end is not an absent one: it does not make the fact ongoing.
	period.To = r.readDate(record, end)

	return period, nil
}

// date reads the first match of a selector as a date. An unreadable date is
// reported and left unknown.
func (r *run) date(record *Record, selector Selector) (ontology.Date, error) {
	match, found, err := first(record, selector)
	if err != nil || !found {
		return ontology.Date{}, err
	}

	return r.readDate(record, match), nil
}

func (r *run) readDate(record *Record, match Match) ontology.Date {
	date, err := r.parseDate(match.Text)
	if err != nil {
		r.report(record, match, err)
		return ontology.Date{}
	}

	return date
}

func (r *run) parseDate(text string) (ontology.Date, error) {
	for _, layout := range r.DateLayouts {
		if date, err := ontology.ParseDateLayout(layout, text); err == nil {
			return date, nil
		}
	}

	date, err := ontology.ParseDate(text)
	if err != nil && len(r.DateLayouts) > 0 {
		err = errors.Wrapf(err, "nor any of the layouts %q", r.DateLayouts)
	}

	return date, errors.WithStack(err)
}

// first returns the first match holding more than punctuation: a "-" in a cell
// means that there is nothing.
func first(record *Record, selector Selector) (Match, bool, error) {
	if selector == nil {
		return Match{}, false, nil
	}

	matches, err := selector.Select(record)
	if err != nil {
		return Match{}, false, errors.WithStack(err)
	}

	for _, match := range matches {
		if ontology.Slug(match.Text) != "" {
			return match, true, nil
		}
	}

	return Match{}, false, nil
}

var errUnreadable = errors.New("unreadable value")

func (r *run) value(relation ontology.RelationDef, text string) (ontology.Value, error) {
	switch relation.Kind {
	case ontology.KindEntity:
		ref, err := r.schema.Resolve(r.ctx, relation.To, text)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		return ref, nil

	case ontology.KindText:
		return ontology.Text(text), nil

	case ontology.KindNumber:
		number, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, errors.Wrapf(errUnreadable, "%q is not a number", text)
		}
		return ontology.Number(number), nil

	case ontology.KindBool:
		switch ontology.Slug(text) {
		case "true":
			return ontology.Bool(true), nil
		case "false":
			return ontology.Bool(false), nil
		}
		return nil, errors.Wrapf(errUnreadable, "%q is neither true nor false", text)

	case ontology.KindDate:
		date, err := r.parseDate(text)
		if err != nil {
			return nil, errors.Wrap(errUnreadable, err.Error())
		}
		return date, nil

	default:
		return nil, errors.Errorf("unexpected kind %q", relation.Kind)
	}
}

func (r *run) report(record *Record, match Match, err error) {
	r.issues = append(r.issues, ontology.Issue{Evidence: r.evidence(record, match), Err: errors.Wrapf(err, "rule %q", r.Name)})
}

// evidence locates a match, or its record when the match has no position.
func (r *run) evidence(record *Record, match Match) ontology.Evidence {
	start, end := match.Start, match.End
	if start == end {
		start, end = record.start, record.end
	}
	if start == end {
		return ontology.Evidence{}
	}

	return ontology.Evidence{Section: r.doc.sectionAt(start), Start: start, End: end}
}

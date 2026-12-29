package query

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

const (
	// maxSelected is the number of entities above which the facts of a relation
	// are all read rather than those of the entities only.
	maxSelected = 500
	// maxRows bounds the memory a query may take.
	maxRows = 100_000
)

// cell is the value of a variable, or its fact. Both are nil for an optional
// pattern that found nothing.
type cell struct {
	value ontology.Value
	fact  *ontology.DatedFact
}

// row holds a cell for each variable.
type row []cell

// Run runs a query on the facts of a reader. What the reader leaves out counts
// as unknown, dates included: restricting it to the documents of a user is
// enough to reveal nothing of the others.
func Run(ctx context.Context, schema *ontology.Schema, reader ontology.Reader, q Query) (*Result, error) {
	p, err := compile(ctx, schema, q)
	if err != nil {
		return nil, err
	}

	e := &execution{plan: p, reader: reader, bound: map[int]bool{}, loaded: map[string][]ontology.DatedFact{}}

	rows, err := e.match(ctx)
	if err != nil {
		return nil, err
	}

	return p.result(rows, q.Limit), nil
}

// dated is a row with the certainty of its conditions.
type dated struct {
	cells     row
	certainty ontology.Certainty
}

type execution struct {
	*plan
	reader ontology.Reader
	bound  map[int]bool
	loaded map[string][]ontology.DatedFact
}

func (e *execution) match(ctx context.Context) ([]dated, error) {
	rows := []dated{{cells: make(row, len(e.slots)), certainty: ontology.Certain}}

	pending := slices.Clone(e.patterns)
	conditions := slices.Clone(e.conditions)

	for len(pending) > 0 {
		next := e.next(pending)
		pat := pending[next]
		pending = slices.Delete(pending, next, next+1)

		facts, err := e.load(ctx, pat, rows)
		if err != nil {
			return nil, err
		}

		if rows, err = e.join(ctx, pat, rows, facts, &conditions); err != nil {
			return nil, err
		}

		if len(rows) == 0 {
			return nil, nil
		}
	}

	return rows, nil
}

// next chooses the pattern to match: the one about known entities, for the
// following ones to have fewer facts to read. Optional ones come last.
func (e *execution) next(pending []*pattern) int {
	best, bestScore := 0, -1
	for i, pat := range pending {
		score := 0
		for _, slot := range []int{pat.subject, pat.object} {
			if e.bound[slot] {
				score += 2
			}
			if len(e.nodes[slot].among) > 0 {
				score++
			}
		}
		if !pat.optional {
			score += 10
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

// load reads the facts of the relations of a pattern, dated by all those that
// tell something of them (see Schema.Timeline), then keeps the ones it accepts.
func (e *execution) load(ctx context.Context, pat *pattern, rows []dated) ([]ontology.DatedFact, error) {
	selection := ontology.Selection{Relations: pat.relations}

	if ids, known := e.identifiers(pat.subject, rows); known {
		selection.Subjects = ids
	} else if ids, known := e.identifiers(pat.object, rows); known {
		selection.Objects = ids

		// In a single-valued relation, the other objects date this one: the
		// facts of the subjects are needed whole.
		if slices.ContainsFunc(pat.relations, func(name string) bool {
			relation, _ := e.schema.Relation(name)
			return relation.SingleValued
		}) {
			facts, err := e.reader.ListFacts(ctx, selection)
			if err != nil {
				return nil, errors.WithStack(err)
			}
			if len(facts) == 0 {
				return nil, nil
			}
			selection.Objects = nil
			if subjects := distinct(facts, func(f ontology.Fact) string { return f.Subject.ID }); len(subjects) <= maxSelected {
				selection.Subjects = subjects
			}
		}
	}

	key := fmt.Sprintf("%q %q %q", selection.Relations, selection.Subjects, selection.Objects)
	timeline, exists := e.loaded[key]
	if !exists {
		facts, err := e.reader.ListFacts(ctx, selection)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		timeline = e.schema.Timeline(facts)
		e.loaded[key] = timeline
	}

	var accepted []ontology.DatedFact
	for _, fact := range timeline {
		if e.accepts(e.nodes[pat.subject], fact.Subject) && e.accepts(e.nodes[pat.object], fact.Object) {
			accepted = append(accepted, fact)
		}
	}

	return accepted, nil
}

// identifiers returns the identifiers a node is limited to, by the query or by
// the rows found so far. It returns false when there are none, or too many.
func (e *execution) identifiers(slot int, rows []dated) ([]string, bool) {
	if among := e.nodes[slot].among; len(among) > 0 {
		var ids []string
		for _, ref := range among[0] {
			if !slices.Contains(ids, ref.ID) {
				ids = append(ids, ref.ID)
			}
		}
		return ids, true
	}

	if !e.bound[slot] {
		return nil, false
	}

	seen := map[string]bool{}
	for _, r := range rows {
		ref, ok := r.cells[slot].value.(ontology.EntityRef)
		if !ok {
			return nil, false
		}
		seen[ref.ID] = true
		if len(seen) > maxSelected {
			return nil, false
		}
	}

	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	return ids, len(ids) > 0
}

func distinct(facts []ontology.Fact, read func(ontology.Fact) string) []string {
	seen := map[string]bool{}
	var values []string
	for _, fact := range facts {
		if value := read(fact); !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	return values
}

// join extends the rows with the facts that agree with them, and applies the
// conditions as soon as their variables are known.
func (e *execution) join(ctx context.Context, pat *pattern, rows []dated, facts []ontology.DatedFact, conditions *[]condition) ([]dated, error) {
	bySubject, byObject := e.bound[pat.subject], e.bound[pat.object]

	// Facts by the values the rows already have.
	keyOf := func(subject, object ontology.Value) string {
		key := ""
		if bySubject {
			key = valueKey(subject)
		}
		if byObject {
			key += "\x00" + valueKey(object)
		}
		return key
	}

	index := map[string][]*ontology.DatedFact{}
	for i := range facts {
		fact := &facts[i]
		if pat.subject == pat.object && !ontology.SameValue(fact.Subject, fact.Object) {
			continue
		}
		key := keyOf(fact.Subject, fact.Object)
		index[key] = append(index[key], fact)
	}

	e.bound[pat.fact], e.bound[pat.subject], e.bound[pat.object] = true, true, true

	var ready []condition
	*conditions = slices.DeleteFunc(*conditions, func(c condition) bool {
		if slices.ContainsFunc(c.slots, func(slot int) bool { return !e.bound[slot] }) {
			return false
		}
		ready = append(ready, c)
		return true
	})

	var joined []dated
	for _, r := range rows {
		if err := ctx.Err(); err != nil {
			return nil, errors.WithStack(err)
		}

		matches := index[keyOf(r.cells[pat.subject].value, r.cells[pat.object].value)]

		if len(matches) == 0 && pat.optional {
			joined = append(joined, r)
			continue
		}

		for _, fact := range matches {
			cells := slices.Clone(r.cells)
			cells[pat.fact].fact = fact
			cells[pat.subject].value = fact.Subject
			cells[pat.object].value = fact.Object

			found := dated{cells: cells, certainty: r.certainty}
			for _, c := range ready {
				found.certainty = min(found.certainty, c.eval(cells))
			}
			if found.certainty == ontology.No {
				continue
			}

			if len(joined) == maxRows {
				return nil, errors.Wrapf(ErrTooManyRows, "more than %d combinations of facts: relate the patterns with common variables, or restrict them", maxRows)
			}
			joined = append(joined, found)
		}
	}

	return joined, nil
}

func valueKey(v ontology.Value) string {
	switch v := v.(type) {
	case nil:
		return ""
	case ontology.EntityRef:
		return "entity:" + v.Type + ":" + v.ID
	default:
		return string(v.Kind()) + ":" + v.String()
	}
}

// result sorts the rows, then merges those with the same values.
func (p *plan) result(rows []dated, limit int) *Result {
	result := &Result{Columns: make([]string, len(p.columns)), Rows: []Row{}}
	for i, c := range p.columns {
		result.Columns[i] = c.name
	}

	type sortable struct {
		dated
		values []ontology.Value
		orders []ontology.Value
	}

	sorted := make([]sortable, len(rows))
	for i, r := range rows {
		s := sortable{dated: r}
		for _, c := range p.columns {
			s.values = append(s.values, c.read(r.cells))
		}
		for _, o := range p.orders {
			s.orders = append(s.orders, o.read(r.cells))
		}
		sorted[i] = s
	}

	slices.SortStableFunc(sorted, func(a, b sortable) int {
		for i, o := range p.orders {
			if n := compareForOrder(a.orders[i], b.orders[i], o.desc); n != 0 {
				return n
			}
		}
		if n := cmp.Compare(b.certainty, a.certainty); n != 0 {
			return n
		}
		for i := range p.columns {
			if n := compareForOrder(a.values[i], b.values[i], false); n != 0 {
				return n
			}
		}
		return 0
	})

	merged := map[string]int{}
	evidence := map[string]bool{}

	for _, s := range sorted {
		var key strings.Builder
		for _, value := range s.values {
			_, _ = fmt.Fprintf(&key, "%q ", valueKey(value))
		}

		index, exists := merged[key.String()]
		if !exists {
			index = len(result.Rows)
			merged[key.String()] = index
			result.Rows = append(result.Rows, Row{Values: s.values, Certainty: s.certainty})
		}

		found := &result.Rows[index]
		found.Certainty = max(found.Certainty, s.certainty)

		for _, c := range s.cells {
			if c.fact == nil {
				continue
			}
			e := c.fact.Evidence
			id := fmt.Sprintf("%d %s %s %d %d", index, e.Source, e.Section, e.Start, e.End)
			if !evidence[id] {
				evidence[id] = true
				found.Evidence = append(found.Evidence, e)
			}
		}
	}

	result.Total = len(result.Rows)
	if limit > 0 && len(result.Rows) > limit {
		result.Rows = result.Rows[:limit]
	}

	return result
}

// compareForOrder orders two values, the unknown ones last whatever the
// direction.
func compareForOrder(a, b ontology.Value, desc bool) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}

	order := compareKnown(a, b)
	if desc {
		return -order
	}
	return order
}

func compareKnown(a, b ontology.Value) int {
	switch a := a.(type) {
	case ontology.Number:
		if b, ok := b.(ontology.Number); ok {
			return cmp.Compare(a, b)
		}
	case ontology.Date:
		if b, ok := b.(ontology.Date); ok {
			return cmp.Or(a.Start().Compare(b.Start()), b.End().Compare(a.End()))
		}
	}
	return cmp.Or(
		cmp.Compare(a.Kind(), b.Kind()),
		cmp.Compare(strings.ToLower(a.String()), strings.ToLower(b.String())),
		cmp.Compare(valueKey(a), valueKey(b)),
	)
}

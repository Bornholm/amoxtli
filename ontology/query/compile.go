package query

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

// plan is a query checked against a schema, its variables being numbered.
type plan struct {
	schema     *ontology.Schema
	slots      map[string]int
	nodes      map[int]*node
	facts      map[int]bool
	patterns   []*pattern
	conditions []condition
	columns    []column
	orders     []order
}

// node holds what all the patterns say of a variable.
type node struct {
	name  string
	types []string
	// among are sets of entities the node must belong to.
	among [][]ontology.EntityRef
	// relations are the relations the node is the subject or the object of,
	// which tell the type of an entity designated by name only.
	mentions []string
	ends     []string
	kinds    []ontology.Kind
}

type pattern struct {
	fact, subject, object int
	relations             []string
	// optional patterns keep the rows they find nothing for.
	optional bool
}

type condition struct {
	slots []int
	eval  func(r row) ontology.Certainty
}

type column struct {
	name string
	read func(r row) ontology.Value
}

type order struct {
	read func(r row) ontology.Value
	desc bool
}

func invalid(format string, args ...any) error {
	return errors.Wrapf(ErrInvalidQuery, format, args...)
}

func compile(ctx context.Context, schema *ontology.Schema, q Query) (*plan, error) {
	p := &plan{schema: schema, slots: map[string]int{}, nodes: map[int]*node{}, facts: map[int]bool{}}

	if len(q.Match) == 0 {
		return nil, invalid("nothing to match")
	}
	if len(q.Return) == 0 {
		return nil, invalid("nothing to return")
	}

	for _, pattern := range q.Match {
		if err := p.addPattern(pattern); err != nil {
			return nil, err
		}
	}

	for _, condition := range q.Where {
		if err := p.addCondition(ctx, condition); err != nil {
			return nil, err
		}
	}

	// Fields that no condition requires must not remove the rows without them.
	for _, c := range q.Return {
		read, err := p.field(c.Field, true)
		if err != nil {
			return nil, err
		}
		name := c.Alias
		if name == "" {
			name = c.String()
		}
		p.columns = append(p.columns, column{name: name, read: read})
	}

	for _, o := range q.OrderBy {
		// An alias of the results can be ordered by.
		if i := slices.IndexFunc(q.Return, func(c Column) bool { return o.Name == "" && c.Alias == o.Var }); i >= 0 {
			p.orders = append(p.orders, order{read: p.columns[i].read, desc: o.Desc})
			continue
		}
		read, err := p.field(o.Field, true)
		if err != nil {
			return nil, err
		}
		p.orders = append(p.orders, order{read: read, desc: o.Desc})
	}

	for _, slot := range p.sortedNodes() {
		if err := p.resolve(ctx, p.nodes[slot]); err != nil {
			return nil, err
		}
	}

	return p, nil
}

func (p *plan) sortedNodes() []int {
	slots := make([]int, 0, len(p.nodes))
	for slot := range p.nodes {
		slots = append(slots, slot)
	}
	slices.Sort(slots)
	return slots
}

// slot numbers a variable, and an anonymous one when the name is empty.
func (p *plan) slot(name string) int {
	if name == "" {
		name = fmt.Sprintf("#%d", len(p.slots))
	}
	slot, exists := p.slots[name]
	if !exists {
		slot = len(p.slots)
		p.slots[name] = slot
	}
	return slot
}

func (p *plan) addPattern(pat Pattern) error {
	for _, name := range pat.Relations {
		if _, exists := p.schema.Relation(name); !exists {
			return invalid("unknown relation %q (known: %s)", name, p.relationNames(""))
		}
	}

	subject, err := p.addNode(pat.Subject)
	if err != nil {
		return err
	}
	object, err := p.addNode(pat.Object)
	if err != nil {
		return err
	}

	fact := p.slot(pat.Fact)
	if p.facts[fact] || p.nodes[fact] != nil {
		return invalid("variable %q is used twice", pat.Fact)
	}
	p.facts[fact] = true

	candidates := pat.Relations
	if len(candidates) == 0 {
		for _, relation := range p.schema.Relations() {
			candidates = append(candidates, relation.Name)
		}
	}

	// Only the relations the types allow: a query going the wrong way is told
	// so rather than answered by nothing.
	var relations []string
	var refused string
	for _, name := range candidates {
		relation, _ := p.schema.Relation(name)
		if p.compatible(p.nodes[subject], relation.From) && p.compatibleObject(p.nodes[object], relation) {
			relations = append(relations, name)
			continue
		}
		to := relation.To
		if relation.Kind != ontology.KindEntity {
			to = "a " + string(relation.Kind)
		}
		refused = fmt.Sprintf("relation %q goes from %s to %s", name, relation.From, to)
	}
	if len(relations) == 0 {
		if len(pat.Relations) == 0 {
			return invalid("no relation of the schema fits a pattern without one")
		}
		return invalid("%s", refused)
	}

	for _, name := range relations {
		relation, _ := p.schema.Relation(name)
		p.nodes[subject].ends = append(p.nodes[subject].ends, relation.From)
		p.nodes[subject].kinds = append(p.nodes[subject].kinds, ontology.KindEntity)
		p.nodes[object].kinds = append(p.nodes[object].kinds, relation.Kind)
		if relation.Kind == ontology.KindEntity {
			p.nodes[object].ends = append(p.nodes[object].ends, relation.To)
		}
	}

	p.patterns = append(p.patterns, &pattern{fact: fact, subject: subject, object: object, relations: relations})

	return nil
}

// compatible reports whether an entity may be both of the types of a node and
// of another one.
func (p *plan) compatible(n *node, typeName string) bool {
	return !slices.ContainsFunc(n.types, func(t string) bool {
		return !p.schema.IsA(t, typeName) && !p.schema.IsA(typeName, t)
	})
}

func (p *plan) compatibleObject(n *node, relation ontology.RelationDef) bool {
	if relation.Kind == ontology.KindEntity {
		return p.compatible(n, relation.To)
	}
	return len(n.types) == 0 && len(n.among) == 0 && len(n.mentions) == 0
}

func (p *plan) addNode(n Node) (int, error) {
	slot := p.slot(n.Var)
	if p.facts[slot] {
		return 0, invalid("variable %q is both a fact and an entity", n.Var)
	}
	if p.nodes[slot] == nil {
		p.nodes[slot] = &node{name: n.Var}
	}
	known := p.nodes[slot]

	if n.Type != "" {
		if !p.schema.IsA(n.Type, n.Type) {
			return 0, invalid("unknown type %q (known: %s)", n.Type, p.typeNames())
		}
		known.types = append(known.types, n.Type)
	}
	if n.ID != "" {
		known.among = append(known.among, []ontology.EntityRef{{ID: n.ID}})
	}
	if n.Name != "" {
		known.mentions = append(known.mentions, n.Name)
	}

	return slot, nil
}

func (p *plan) typeNames() string {
	var names []string
	for _, def := range p.schema.Types() {
		names = append(names, def.Name)
	}
	return strings.Join(names, ", ")
}

// relationNames lists the relations, those from a type when one is given.
func (p *plan) relationNames(from string) string {
	var names []string
	for _, relation := range p.schema.Relations() {
		if from == "" || p.schema.IsA(from, relation.From) {
			names = append(names, relation.Name)
		}
	}
	return strings.Join(names, ", ")
}

// resolve finds the entities the names of a node designate.
func (p *plan) resolve(ctx context.Context, n *node) error {
	for _, mention := range n.mentions {
		refs, err := p.lookup(ctx, n, mention)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return errors.Wrapf(ontology.ErrUnknownEntity, "%q", mention)
		}
		n.among = append(n.among, refs)
	}
	return nil
}

func (p *plan) lookup(ctx context.Context, n *node, mention string) ([]ontology.EntityRef, error) {
	types := n.types
	if len(types) == 0 {
		types = n.ends
	}

	var refs []ontology.EntityRef
	for i, typeName := range types {
		if slices.Contains(types[:i], typeName) {
			continue
		}
		ref, err := p.schema.Resolve(ctx, typeName, mention)
		if errors.Is(err, ontology.ErrUnknownEntity) {
			continue
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}
		refs = append(refs, ref)
	}

	return refs, nil
}

// accepts reports whether a value fits what is known of a node.
func (p *plan) accepts(n *node, value ontology.Value) bool {
	if len(n.types) == 0 && len(n.among) == 0 {
		return true
	}

	ref, ok := value.(ontology.EntityRef)
	if !ok {
		return false
	}

	for _, typeName := range n.types {
		if !p.schema.IsA(ref.Type, typeName) {
			return false
		}
	}
	for _, refs := range n.among {
		if !p.isAmong(ref, refs) {
			return false
		}
	}

	return true
}

// isAmong accepts the subtypes of an entity: a name the schema does not know is
// resolved to the type of the query, when a rule may have been more precise.
func (p *plan) isAmong(ref ontology.EntityRef, refs []ontology.EntityRef) bool {
	return slices.ContainsFunc(refs, func(known ontology.EntityRef) bool {
		return ref.ID == known.ID && (known.Type == "" || p.schema.IsA(ref.Type, known.Type))
	})
}

func (p *plan) factSlot(name string) (int, error) {
	slot, exists := p.slots[name]
	if !exists || !p.facts[slot] {
		return 0, invalid("%q is not the variable of a fact, as r is in (a)-[r:relation]->(b)", name)
	}
	return slot, nil
}

// field returns how to read a field. Reading a relation of an entity adds the
// pattern that finds it, optional or not.
func (p *plan) field(f Field, optional bool) (func(r row) ontology.Value, error) {
	slot, exists := p.slots[f.Var]
	if !exists {
		return nil, invalid("unknown variable %q", f.Var)
	}

	if p.facts[slot] {
		switch f.Name {
		case "from":
			return readFact(slot, func(f ontology.Fact) ontology.Value { return knownDate(f.Valid.From) }), nil
		case "to":
			return readFact(slot, func(f ontology.Fact) ontology.Value { return knownDate(f.Valid.To) }), nil
		case "observed":
			return readFact(slot, func(f ontology.Fact) ontology.Value { return knownDate(f.ObservedAt) }), nil
		case "relation":
			return readFact(slot, func(f ontology.Fact) ontology.Value { return ontology.Text(f.Relation) }), nil
		default:
			return nil, invalid("%q: a fact has the fields from, to, observed and relation", f)
		}
	}

	if f.Name != "" && !slices.Contains(p.nodes[slot].kinds, ontology.KindEntity) {
		return nil, invalid("%q: %s is a value, only entities have fields", f, f.Var)
	}

	switch f.Name {
	case "":
		return func(r row) ontology.Value { return r[slot].value }, nil
	case "name":
		return readEntity(slot, func(ref ontology.EntityRef) ontology.Value { return ontology.Text(ref.String()) }), nil
	case "id":
		return readEntity(slot, func(ref ontology.EntityRef) ontology.Value { return ontology.Text(ref.ID) }), nil
	case "type":
		return readEntity(slot, func(ref ontology.EntityRef) ontology.Value { return ontology.Text(ref.Type) }), nil
	}

	object, err := p.property(slot, f, optional)
	if err != nil {
		return nil, err
	}

	return func(r row) ontology.Value { return r[object].value }, nil
}

// property returns the slot of the object of a relation read as a field.
func (p *plan) property(subject int, f Field, optional bool) (int, error) {
	if object, exists := p.slots[f.String()]; exists {
		return object, nil
	}

	if _, exists := p.schema.Relation(f.Name); !exists {
		known := []string{"name", "id", "type"}
		for _, typeName := range append(slices.Clone(p.nodes[subject].types), p.nodes[subject].ends...) {
			for name := range strings.SplitSeq(p.relationNames(typeName), ", ") {
				if name != "" && !slices.Contains(known, name) {
					known = append(known, name)
				}
			}
		}
		return 0, invalid("%q has no field %q (known: %s)", f.Var, f.Name, strings.Join(known, ", "))
	}

	if err := p.addPattern(Pattern{Subject: Node{Var: f.Var}, Relations: []string{f.Name}, Object: Node{Var: f.String()}}); err != nil {
		return 0, err
	}
	p.patterns[len(p.patterns)-1].optional = optional

	return p.slots[f.String()], nil
}

func readFact(slot int, read func(ontology.Fact) ontology.Value) func(r row) ontology.Value {
	return func(r row) ontology.Value {
		if r[slot].fact == nil {
			return nil
		}
		return read(r[slot].fact.Fact)
	}
}

func readEntity(slot int, read func(ontology.EntityRef) ontology.Value) func(r row) ontology.Value {
	return func(r row) ontology.Value {
		ref, ok := r[slot].value.(ontology.EntityRef)
		if !ok {
			return nil
		}
		return read(ref)
	}
}

func knownDate(date ontology.Date) ontology.Value {
	if date.IsZero() {
		return nil
	}
	return date
}

func (p *plan) addCondition(ctx context.Context, c Condition) error {
	switch c := c.(type) {
	case Compare:
		return p.addCompare(ctx, c)

	case During:
		slot, err := p.factSlot(c.Fact)
		if err != nil {
			return err
		}
		if !c.From.IsZero() && !c.To.IsZero() && !c.From.Start().Before(c.To.End()) {
			return invalid("%s is after %s", c.From, c.To)
		}
		p.when([]int{slot}, func(r row) ontology.Certainty { return r[slot].fact.When.During(c.From, c.To) })
		return nil

	case Overlaps:
		return p.addBoth(c.Fact, c.Other, ontology.Extent.Overlaps)

	case Since:
		return p.addBoth(c.Fact, c.Other, ontology.Extent.Since)

	default:
		return invalid("unknown condition %T", c)
	}
}

func (p *plan) when(slots []int, eval func(r row) ontology.Certainty) {
	p.conditions = append(p.conditions, condition{slots: slots, eval: eval})
}

func (p *plan) addBoth(fact, other string, test func(a, b ontology.Extent) ontology.Certainty) error {
	a, err := p.factSlot(fact)
	if err != nil {
		return err
	}
	b, err := p.factSlot(other)
	if err != nil {
		return err
	}
	p.when([]int{a, b}, func(r row) ontology.Certainty { return test(r[a].fact.When, r[b].fact.When) })
	return nil
}

func (p *plan) addCompare(ctx context.Context, c Compare) error {
	if !slices.Contains([]Op{Equal, NotEqual, Less, LessOrEqual, Greater, GreaterOrEqual, Contains}, c.Op) {
		return invalid("unknown operator %q", c.Op)
	}

	slot, exists := p.slots[c.Field.Var]
	if !exists {
		return invalid("unknown variable %q", c.Field.Var)
	}

	if c.With != "" {
		return p.addSame(slot, c)
	}

	if c.Value == nil {
		return invalid("%s: nothing to compare to", c.Field)
	}

	// The dates of a fact are compared with what the other facts tell of them.
	if p.facts[slot] && (c.Field.Name == "from" || c.Field.Name == "to") {
		date, err := asDate(c.Field, c.Value)
		if err != nil {
			return err
		}
		if c.Op == Contains {
			return invalid("%s: %s compares texts", c.Field, c.Op)
		}
		p.when([]int{slot}, func(r row) ontology.Certainty {
			extent := r[slot].fact.When
			if c.Field.Name == "from" {
				return compareDates(extent.Start, c.Op, date)
			}
			return compareDates(extent.End, c.Op, date)
		})
		return nil
	}

	read, err := p.field(c.Field, false)
	if err != nil {
		return err
	}

	kinds := []ontology.Kind{ontology.KindText}
	needed := slot
	switch {
	case p.facts[slot]:
		if c.Field.Name == "observed" {
			kinds = []ontology.Kind{ontology.KindDate}
		}
	case c.Field.Name == "id", c.Field.Name == "type":
	default:
		if c.Field.Name != "name" {
			needed = p.slots[c.Field.String()]
		}
		if n := p.nodes[needed]; slices.Contains(n.kinds, ontology.KindEntity) {
			if name, isText := c.Value.(ontology.Text); isText {
				return p.addName(ctx, needed, c, name)
			}
		}
		if c.Field.Name != "name" {
			kinds = p.nodes[needed].kinds
		}
	}

	value, err := literalFor(c, kinds)
	if err != nil {
		return err
	}

	p.when([]int{needed}, func(r row) ontology.Certainty { return compareValues(read(r), c.Op, value) })

	return nil
}

// addName compares an entity to a name, understood as in the documents: aliases
// included.
func (p *plan) addName(ctx context.Context, slot int, c Compare, name ontology.Text) error {
	n := p.nodes[slot]

	switch c.Op {
	case Equal:
		n.mentions = append(n.mentions, string(name))
		return nil

	case NotEqual:
		refs, err := p.lookup(ctx, n, string(name))
		if err != nil {
			return err
		}
		p.when([]int{slot}, func(r row) ontology.Certainty {
			ref, ok := r[slot].value.(ontology.EntityRef)
			return certainty(ok && !p.isAmong(ref, refs))
		})
		return nil

	default:
		p.when([]int{slot}, func(r row) ontology.Certainty {
			ref, ok := r[slot].value.(ontology.EntityRef)
			if !ok {
				return ontology.No
			}
			return compareValues(ontology.Text(ref.String()), c.Op, name)
		})
		return nil
	}
}

// addSame compares two variables.
func (p *plan) addSame(slot int, c Compare) error {
	other, exists := p.slots[c.With]
	if !exists {
		return invalid("unknown variable %q", c.With)
	}
	if c.Field.Name != "" || p.facts[slot] || p.facts[other] || (c.Op != Equal && c.Op != NotEqual) {
		return invalid("%s %s %s: only two entities or two values can be compared, with = or <>", c.Field, c.Op, c.With)
	}
	p.when([]int{slot, other}, func(r row) ontology.Certainty {
		return certainty(ontology.SameValue(r[slot].value, r[other].value) == (c.Op == Equal))
	})
	return nil
}

func certainty(holds bool) ontology.Certainty {
	if holds {
		return ontology.Certain
	}
	return ontology.No
}

func asDate(field Field, value ontology.Value) (ontology.Date, error) {
	switch value := value.(type) {
	case ontology.Date:
		if !value.IsZero() {
			return value, nil
		}
	case ontology.Text:
		date, err := ontology.ParseDate(string(value))
		if err != nil {
			return ontology.Date{}, invalid("%s: %s", field, err)
		}
		return date, nil
	}
	return ontology.Date{}, invalid("%s: expected a date such as \"2024-04\", got %s", field, value)
}

// literalFor returns the literal of a comparison with one of the given kinds.
func literalFor(c Compare, kinds []ontology.Kind) (ontology.Value, error) {
	kind := c.Value.Kind()

	switch {
	case c.Op == Contains:
		if kind != ontology.KindText || !slices.Contains(kinds, ontology.KindText) {
			return nil, invalid("%s: %s compares texts", c.Field, c.Op)
		}
		return c.Value, nil

	case slices.Contains(kinds, kind) && kind != ontology.KindEntity:
		if kind == ontology.KindBool && c.Op != Equal && c.Op != NotEqual {
			return nil, invalid("%s: %s cannot compare booleans", c.Field, c.Op)
		}
		return c.Value, nil

	case slices.Contains(kinds, ontology.KindDate):
		return asDate(c.Field, c.Value)

	case slices.Contains(kinds, ontology.KindEntity):
		return nil, invalid("%s is an entity, to compare to a name", c.Field)

	default:
		return nil, invalid("%s: expected a %s, got the %s %s", c.Field, kinds[0], kind, c.Value)
	}
}

func compareValues(value ontology.Value, op Op, literal ontology.Value) ontology.Certainty {
	if value == nil {
		// Only the date of a document may be missing here.
		return ontology.Possible
	}
	if value.Kind() != literal.Kind() {
		return ontology.No
	}

	switch value := value.(type) {
	case ontology.Date:
		return compareDates(func() (time.Time, time.Time) {
			return value.Start(), value.End().Add(-time.Nanosecond)
		}, op, literal.(ontology.Date))

	case ontology.Text:
		text, other := string(value), string(literal.(ontology.Text))
		if op == Contains {
			return certainty(strings.Contains(strings.ToLower(text), strings.ToLower(other)))
		}
		return certainty(holds(strings.Compare(text, other), op))

	case ontology.Number:
		number, other := value, literal.(ontology.Number)
		switch {
		case number < other:
			return certainty(holds(-1, op))
		case number > other:
			return certainty(holds(1, op))
		default:
			return certainty(holds(0, op))
		}

	default:
		return certainty(ontology.SameValue(value, literal) == (op == Equal))
	}
}

// holds applies an operator to the result of a comparison.
func holds(order int, op Op) bool {
	switch op {
	case Equal:
		return order == 0
	case NotEqual:
		return order != 0
	case Less:
		return order < 0
	case LessOrEqual:
		return order <= 0
	case Greater:
		return order > 0
	default:
		return order >= 0
	}
}

// compareDates compares a moment known to be between two others, included, to
// a date covering a period: before it, during it or after it.
func compareDates(moment func() (time.Time, time.Time), op Op, date ontology.Date) ontology.Certainty {
	earliest, latest := moment()
	start, end := date.Start(), date.End()

	// before tells whether the moment is before a limit.
	before := func(limit time.Time) ontology.Certainty {
		switch {
		case latest.Before(limit):
			return ontology.Certain
		case earliest.Before(limit):
			return ontology.Possible
		default:
			return ontology.No
		}
	}

	switch op {
	case Less:
		return before(start)
	case LessOrEqual:
		return before(end)
	case Greater:
		return not(before(end))
	case GreaterOrEqual:
		return not(before(start))
	case NotEqual:
		return not(min(before(end), not(before(start))))
	default:
		return min(before(end), not(before(start)))
	}
}

func not(c ontology.Certainty) ontology.Certainty {
	return ontology.Certain - c
}

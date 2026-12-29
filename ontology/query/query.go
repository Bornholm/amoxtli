// Package query finds facts by describing how they relate.
//
// A Query is plain data, to be written in Go or read by Parse from a subset of
// openCypher:
//
//	MATCH (p:Project)-[:client]->(:Company {name: "Acme"}), (p)-[u:uses]->(s:Software)
//	WHERE at(u, "2024") AND p.budget > 10000
//	RETURN p, s, u.from ORDER BY u.from DESC LIMIT 10
//
// Three things differ from Cypher:
//
//   - a row tells how certain it is, since facts are dated imprecisely. Without
//     any condition on time, a fact counts whenever it was true;
//   - rows are distinct. Each gives every document that states it;
//   - a fact missing from the documents is not a false one: nothing can ask for
//     the entities without a relation.
package query

import (
	"github.com/bornholm/amoxtli/ontology"
	"github.com/pkg/errors"
)

var (
	// ErrInvalidQuery is returned for a query that cannot be run with the
	// schema. Wrapped errors match it with errors.Is.
	ErrInvalidQuery = errors.New("invalid query")
	// ErrTooManyRows is returned for a query combining too many facts, because
	// its patterns share no variable typically.
	ErrTooManyRows = errors.New("too many rows")
)

// Query describes facts, and what to return of them.
type Query struct {
	// Match holds the facts to find together. Those sharing a variable are
	// about the same entity.
	Match []Pattern
	// Where holds conditions that must all be met.
	Where   []Condition
	Return  []Column
	OrderBy []Order
	// Limit bounds the number of rows, 0 for no limit.
	Limit int
}

// Pattern describes a fact.
type Pattern struct {
	// Fact names the fact, to use its dates. It may be empty.
	Fact    string
	Subject Node
	// Relations are the accepted relations, any of them when empty.
	Relations []string
	Object    Node
}

// Node describes the subject or the object of a fact. The zero Node accepts
// anything.
type Node struct {
	// Var names the node, to use it elsewhere. It may be empty.
	Var string
	// Type is a type of entities, its subtypes included.
	Type string
	// Name designates an entity as the documents do: by label or alias.
	Name string
	// ID is the exact identifier of an entity.
	ID string
}

// Field designates a variable, or a property of it:
//
//   - for an entity: "name", "id", "type", or any relation it is the subject
//     of;
//   - for a fact: "from" and "to", its period as stated, "observed", the date
//     of its document, and "relation".
type Field struct {
	Var  string
	Name string
}

// String returns the field as written in a query.
func (f Field) String() string {
	if f.Name == "" {
		return f.Var
	}
	return f.Var + "." + f.Name
}

// Column is a field to return.
type Column struct {
	Field
	// Alias is the name of the column, that of the field when empty.
	Alias string
}

// Order sorts the rows. Unknown values come last.
type Order struct {
	Field
	Desc bool
}

// Condition is a condition on a row: Compare, During, Overlaps or Since.
type Condition interface {
	condition()
}

// Op is a comparison operator.
type Op string

const (
	Equal          Op = "="
	NotEqual       Op = "<>"
	Less           Op = "<"
	LessOrEqual    Op = "<="
	Greater        Op = ">"
	GreaterOrEqual Op = ">="
	// Contains looks for a text in another, ignoring case.
	Contains Op = "CONTAINS"
)

// Compare compares a field to a literal, or to another variable when With is
// set. A date may be given as an ISO 8601 text; "2024" is the whole year.
type Compare struct {
	Field Field
	Op    Op
	Value ontology.Value
	// With is a variable to compare to in place of Value, with Equal or
	// NotEqual.
	With string
}

// During requires a fact to hold at some point between two dates, both
// included. A zero date leaves its side unbounded.
type During struct {
	Fact     string
	From, To ontology.Date
}

// Overlaps requires two facts to hold at a same moment.
type Overlaps struct {
	Fact, Other string
}

// Since requires a fact to hold at some point once another one has started.
type Since struct {
	Fact, Other string
}

func (Compare) condition()  {}
func (During) condition()   {}
func (Overlaps) condition() {}
func (Since) condition()    {}

// Result holds the rows found by a query.
type Result struct {
	Columns []string
	Rows    []Row
	// Total is the number of rows without the limit.
	Total int
}

// Row is an answer.
type Row struct {
	// Values are those of the columns, nil when unknown.
	Values []ontology.Value
	// Certainty is Certain or Possible.
	Certainty ontology.Certainty
	// Evidence is where the facts of the row are stated.
	Evidence []ontology.Evidence
}

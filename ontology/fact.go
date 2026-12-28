package ontology

import (
	"net/url"
	"strconv"

	"github.com/bornholm/amoxtli/model"
)

// Kind is the kind of a Value.
type Kind string

const (
	KindEntity Kind = "entity"
	KindText   Kind = "text"
	KindNumber Kind = "number"
	KindBool   Kind = "bool"
	KindDate   Kind = "date"
)

// Value is the object of a fact: an EntityRef, or a literal (Text, Number,
// Bool, Date).
type Value interface {
	Kind() Kind
	String() string
	// identity distinguishes the value from any other one of the same kind.
	identity() string
}

// EntityRef designates an entity. Type and ID identify it; Label is only how to
// show it, so compare two references with Is rather than ==.
type EntityRef struct {
	Type  string
	ID    string
	Label string
}

// Is reports whether both references designate the same entity.
func (r EntityRef) Is(other EntityRef) bool {
	return r.Type == other.Type && r.ID == other.ID
}

// Kind implements Value.
func (r EntityRef) Kind() Kind { return KindEntity }

// String implements Value.
func (r EntityRef) String() string {
	if r.Label != "" {
		return r.Label
	}
	return r.ID
}

// Type names cannot hold the separator, see validateName.
func (r EntityRef) identity() string { return r.Type + ":" + r.ID }

// Text is a literal text.
type Text string

// Kind implements Value.
func (t Text) Kind() Kind { return KindText }

// String implements Value.
func (t Text) String() string { return string(t) }

func (t Text) identity() string { return string(t) }

// Number is a literal number.
type Number float64

// Kind implements Value.
func (n Number) Kind() Kind { return KindNumber }

// String implements Value.
func (n Number) String() string { return strconv.FormatFloat(float64(n), 'f', -1, 64) }

func (n Number) identity() string {
	if n == 0 {
		// Zero and negative zero are the same number.
		return "0"
	}
	return n.String()
}

// Bool is a literal boolean.
type Bool bool

// Kind implements Value.
func (b Bool) Kind() Kind { return KindBool }

// String implements Value.
func (b Bool) String() string { return strconv.FormatBool(bool(b)) }

func (b Bool) identity() string { return b.String() }

// Kind implements Value.
func (d Date) Kind() Kind { return KindDate }

// The ISO form tells the precision too.
func (d Date) identity() string { return d.String() }

// SameValue reports whether a and b are the same entity or the same literal.
func SameValue(a, b Value) bool {
	return valueKey(a) == valueKey(b)
}

// valueKey identifies a value among those of every kind.
func valueKey(v Value) string {
	if v == nil {
		return ""
	}
	return string(v.Kind()) + ":" + v.identity()
}

// Evidence is where a fact is stated.
type Evidence struct {
	// Source is the source of the document. A fact always has one: it is what
	// removes the fact along with its document, and what tells who may read it.
	Source *url.URL
	// Section is the section stating the fact, empty when it comes from the
	// document as a whole, its metadata typically.
	Section model.SectionID
	// Start and End delimit the passage in the content of the document. Both
	// are zero when the fact does not come from a passage.
	Start int
	End   int
}

// Fact states that a relation holds between a subject and an object, over a
// period.
type Fact struct {
	Subject  EntityRef
	Relation string
	Object   Value
	// Valid is when the fact is true.
	Valid Period
	// ObservedAt is when the fact was stated: the date of the document, not
	// that of its indexing. A fact without any known period is known to be true
	// at that date, and only then.
	ObservedAt Date
	Evidence   Evidence
}

// statement identifies what a fact says, wherever it comes from.
type statement struct {
	subject, relation, object string
	from, to, observed        string
	ongoing                   bool
}

func (f Fact) statement() statement {
	return statement{
		subject:  f.Subject.identity(),
		relation: f.Relation,
		object:   valueKey(f.Object),
		// The ISO form tells the precision too.
		from:     f.Valid.From.String(),
		to:       f.Valid.To.String(),
		observed: f.ObservedAt.String(),
		ongoing:  f.Valid.Ongoing,
	}
}

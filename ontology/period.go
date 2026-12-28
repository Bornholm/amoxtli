package ontology

import (
	"github.com/pkg/errors"
)

// ErrInvalidPeriod is returned for a period that cannot exist. Wrapped errors
// match it with errors.Is.
var ErrInvalidPeriod = errors.New("invalid period")

// Period is when a fact is true, as far as it is known. A zero From or To is an
// unknown bound; the zero Period says nothing.
//
// Both bounds are inclusive: a fact valid until 2019 still held at some point
// of 2019.
type Period struct {
	From Date
	To   Date
	// Ongoing says that the fact had not ended when it was stated, which an
	// unknown To does not say. It says nothing of what happened after
	// Fact.ObservedAt.
	Ongoing bool
}

// Since returns the period of a fact started at a date and not ended yet.
func Since(from Date) Period {
	return Period{From: from, Ongoing: true}
}

// Until returns the period of a fact ended at a date, whose start is unknown.
func Until(to Date) Period {
	return Period{To: to}
}

// Between returns the period of a fact started and ended at known dates.
func Between(from, to Date) Period {
	return Period{From: from, To: to}
}

// On returns the period of an event.
func On(date Date) Period {
	return Period{From: date, To: date}
}

// IsZero reports whether the period says nothing.
func (p Period) IsZero() bool {
	return p.From.IsZero() && p.To.IsZero() && !p.Ongoing
}

// Equal reports whether both periods say the same thing.
func (p Period) Equal(other Period) bool {
	return p.From.Equal(other.From) && p.To.Equal(other.To) && p.Ongoing == other.Ongoing
}

// Validate reports a period that ends before it starts, or that is both ended
// and ongoing.
func (p Period) Validate() error {
	if p.Ongoing && !p.To.IsZero() {
		return errors.Wrapf(ErrInvalidPeriod, "ended at %s and ongoing", p.To)
	}

	if !p.From.IsZero() && !p.To.IsZero() && !p.From.Start().Before(p.To.End()) {
		return errors.Wrapf(ErrInvalidPeriod, "from %s to %s", p.From, p.To)
	}

	return nil
}

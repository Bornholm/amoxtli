package ontology

import (
	"time"
)

// Certainty is what is known of a fact at a given time.
type Certainty int

const (
	// No means that the fact does not hold.
	No Certainty = iota
	// Possible means that nothing known excludes nor proves the fact.
	Possible
	// Certain means that the fact holds, provided its document is right.
	Certain
)

// String implements fmt.Stringer.
func (c Certainty) String() string {
	switch c {
	case Certain:
		return "certain"
	case Possible:
		return "possible"
	default:
		return "no"
	}
}

// tick is the resolution of time.
const tick = time.Nanosecond

// farPast and farFuture stand for unknown bounds: far beyond any date a
// document holds, yet safe to compare and shift. always reaches past both.
var (
	farPast      = time.Unix(-1<<55, 0).UTC()
	farFuture    = time.Unix(1<<55, 0).UTC()
	alwaysBefore = farPast.Add(-time.Hour)
	alwaysAfter  = farFuture.Add(time.Hour)
)

// Extent is what is known of the uninterrupted time a fact holds: the earliest
// and latest moments it may have started, and those it may have ended.
//
// The fact holds from its start, included, to its end, excluded.
type Extent struct {
	startMin, startMax time.Time
	endMin, endMax     time.Time
}

// Extent returns what the fact alone tells of the time it holds. Use
// Schema.Timeline to take the other facts into account.
func (f Fact) Extent() Extent {
	extent := Extent{startMin: farPast, startMax: farFuture, endMin: farPast, endMax: farFuture}

	if from := f.Valid.From; !from.IsZero() {
		extent.startMin, extent.startMax = from.Start(), from.End().Add(-tick)
	}

	if to := f.Valid.To; !to.IsZero() {
		extent.endMin, extent.endMax = to.Start().Add(tick), to.End()
	}

	// A fact stated as ongoing, or without any period, holds when it is stated
	// — except one announced for later ("from 2026 on", in 2025).
	if observed := f.ObservedAt; !observed.IsZero() && (f.Valid.Ongoing || f.Valid.IsZero()) && extent.startMin.Before(observed.End()) {
		extent.startMax = earliest(extent.startMax, observed.End().Add(-tick))
		extent.endMin = latest(extent.endMin, observed.Start().Add(tick))
	}

	return extent.ordered()
}

// ordered applies that a fact starts before it ends.
func (e Extent) ordered() Extent {
	e.startMax = earliest(e.startMax, e.endMax.Add(-tick))
	e.endMin = latest(e.endMin, e.startMin.Add(tick))
	return e
}

// At tells whether the fact holds at a date: at some point of it, for a date
// covering a year, a month or a day.
func (e Extent) At(date Date) Certainty {
	return e.During(date, date)
}

// During tells whether the fact holds at some point between two dates, both
// included. An unknown date leaves its side unbounded.
func (e Extent) During(from, to Date) Certainty {
	start, end := alwaysBefore, alwaysAfter
	if !from.IsZero() {
		start = from.Start()
	}
	if !to.IsZero() {
		end = to.End()
	}

	switch {
	case !start.Before(end):
		return No
	case e.startMax.Before(end) && e.endMin.After(start):
		return Certain
	case e.startMin.Before(end) && e.endMax.After(start):
		return Possible
	default:
		return No
	}
}

// Start returns the earliest and the latest moments the fact may have started.
// An unknown bound is billions of years away.
func (e Extent) Start() (earliest, latest time.Time) {
	return e.startMin, e.startMax
}

// End returns the earliest and the latest moments that may be the last one the
// fact holds. An unknown bound is billions of years away.
func (e Extent) End() (earliest, latest time.Time) {
	return e.endMin.Add(-tick), e.endMax.Add(-tick)
}

// Overlaps tells whether both facts hold at a same moment.
func (e Extent) Overlaps(other Extent) Certainty {
	return min(e.Since(other), other.Since(e))
}

// Since tells whether the fact holds at some point once the other one has
// started, be it over since.
func (e Extent) Since(other Extent) Certainty {
	switch {
	case e.endMin.After(other.startMax):
		return Certain
	case e.endMax.After(other.startMin):
		return Possible
	default:
		return No
	}
}

// known returns the narrowest time, bounds included, in which the fact is known
// to have held at some moment.
func (e Extent) known() (from, to time.Time) {
	lastKnown := e.endMin.Add(-tick)
	return earliest(e.startMax, lastKnown), latest(e.startMax, lastKnown)
}

// DatedFact is a fact with what is known of the time it holds.
type DatedFact struct {
	Fact
	// When takes into account the other facts of the timeline, unlike
	// Fact.Extent.
	When Extent
}

// Timeline returns the facts, in the same order, with what they imply on each
// other:
//
//   - in a single-valued relation, a fact ends at the latest when a later one
//     with another object starts, and starts at the earliest when an earlier
//     one ends;
//   - a fact whose end is known ends the earlier statements of the same fact.
//     In a relation with several values, nothing else does: using Oracle does
//     not tell that PostgreSQL was dropped.
//
// Facts that contradict each other — two objects at the same time in a
// single-valued relation — and facts whose order is unknown are left as they
// are.
//
// The result depends on the facts given: pass all those known of a subject and
// a relation. The document filter of a user belongs before this call, so that
// the dates reveal nothing of the documents they cannot read.
func (s *Schema) Timeline(facts []Fact) []DatedFact {
	timeline := make([]DatedFact, len(facts))
	extents := make([]Extent, len(facts))

	// The facts that say something of each other: the statements of the same
	// fact, and the facts of a subject in a single-valued relation.
	type key struct{ subject, relation, object string }
	statements, exclusive := map[key][]int{}, map[key][]int{}

	for i, fact := range facts {
		extents[i] = fact.Extent()
		timeline[i] = DatedFact{Fact: fact, When: extents[i]}

		group := key{subject: fact.Subject.identity(), relation: fact.Relation}
		if relation, exists := s.relations[fact.Relation]; exists && relation.SingleValued {
			exclusive[group] = append(exclusive[group], i)
		}

		group.object = valueKey(fact.Object)
		statements[group] = append(statements[group], i)
	}

	for _, group := range statements {
		for _, ended := range group {
			if facts[ended].Valid.To.IsZero() {
				continue
			}
			for _, i := range group {
				if i != ended {
					timeline[i].When = timeline[i].When.endedBy(extents[i], extents[ended])
				}
			}
		}
	}

	for _, group := range exclusive {
		for _, i := range group {
			for _, other := range group {
				if !SameValue(facts[i].Object, facts[other].Object) {
					timeline[i].When = timeline[i].When.exclusiveWith(extents[i], extents[other])
				}
			}
		}
	}

	return timeline
}

// exclusiveWith narrows e, first known as own, by a fact that cannot hold at the
// same time.
func (e Extent) exclusiveWith(own, other Extent) Extent {
	ownFrom, ownTo := own.known()
	otherFrom, otherTo := other.known()

	switch {
	case ownTo.Before(otherFrom):
		e.endMax = earliest(e.endMax, other.startMax)
	case otherTo.Before(ownFrom):
		e.startMin = latest(e.startMin, other.endMin)
	}

	return e.ordered()
}

// endedBy narrows e, first known as own, by another statement of the same fact
// telling when it ended.
func (e Extent) endedBy(own, ended Extent) Extent {
	ownFrom, ownTo := own.known()

	switch {
	case ownTo.Before(ended.endMin):
		e.endMax = earliest(e.endMax, ended.endMax)
	case !ownFrom.Before(ended.endMax):
		// Stated again after its end: it started anew.
		e.startMin = latest(e.startMin, ended.endMin)
	}

	return e.ordered()
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

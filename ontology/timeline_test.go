package ontology

import (
	"math/rand/v2"
	"testing"
	"time"
)

func TestExtentOfASingleFact(t *testing.T) {
	june := Month(2019, time.June)

	for _, tc := range []struct {
		name  string
		fact  Fact
		at    Date
		wants Certainty
	}{
		{"undated", Fact{}, Year(2019), Possible},
		{"stated that year", Fact{ObservedAt: Year(2019)}, Year(2019), Certain},
		{"stated some time that year", Fact{ObservedAt: Year(2019)}, june, Possible},
		{"stated later", Fact{ObservedAt: Year(2019)}, Year(2015), Possible},

		{"before the start", Fact{Valid: Since(june)}, Month(2019, time.May), No},
		{"during the start", Fact{Valid: Since(june)}, june, Certain},
		{"ongoing, unknown statement date", Fact{Valid: Since(june)}, Year(2020), Possible},
		{"ongoing when stated", Fact{Valid: Since(june), ObservedAt: Year(2021)}, Year(2020), Certain},
		{"ongoing, after the statement", Fact{Valid: Since(june), ObservedAt: Year(2021)}, Year(2022), Possible},
		{"unknown end", Fact{Valid: Period{From: june}, ObservedAt: Year(2021)}, Year(2020), Possible},
		{"announced", Fact{Valid: Since(Year(2026)), ObservedAt: Year(2025)}, Year(2025), No},
		{"announced, once started", Fact{Valid: Since(Year(2026)), ObservedAt: Year(2025)}, Year(2026), Certain},

		{"the year of the end", Fact{Valid: Until(Year(2019))}, Year(2019), Certain},
		{"a month of the year of the end", Fact{Valid: Until(Year(2019))}, june, Possible},
		{"after the end", Fact{Valid: Until(Year(2019))}, Year(2020), No},
		{"long before the end", Fact{Valid: Until(Year(2019))}, Year(2000), Possible},
		{"between", Fact{Valid: Between(Year(2017), Year(2019))}, Year(2018), Certain},

		{"event", Fact{Valid: On(june)}, june, Certain},
		{"event, wider question", Fact{Valid: On(june)}, Year(2019), Certain},
		{"event, narrower question", Fact{Valid: On(june)}, Day(2019, time.June, 3), Possible},
		{"event, other month", Fact{Valid: On(june)}, Month(2019, time.July), No},
	} {
		if got := tc.fact.Extent().At(tc.at); got != tc.wants {
			t.Errorf("%s: at %s: expected %s, got %s", tc.name, tc.at, tc.wants, got)
		}
	}
}

func TestExtentDuring(t *testing.T) {
	extent := Fact{Valid: Between(Year(2017), Year(2019))}.Extent()

	for _, tc := range []struct {
		from, to Date
		want     Certainty
	}{
		{Date{}, Date{}, Certain},
		{Year(2010), Year(2030), Certain},
		{Year(2020), Date{}, No},
		{Date{}, Year(2016), No},
		{Date{}, Year(2017), Certain},
		{Year(2019), Date{}, Certain},
		{Year(2030), Year(2010), No},
	} {
		if got := extent.During(tc.from, tc.to); got != tc.want {
			t.Errorf("during [%s, %s]: expected %s, got %s", tc.from, tc.to, tc.want, got)
		}
	}

	if got := (Fact{}).Extent().During(Date{}, Date{}); got != Certain {
		t.Errorf("an undated fact held at some time: expected certain, got %s", got)
	}
}

func timelineSchema(t *testing.T) *Schema {
	return mustSchema(t,
		Type("Project"), Type("Person"), Type("Software"),
		Relation("manager", "Project", "Person", SingleValued()),
		Relation("uses", "Project", "Software"),
	)
}

func about(relation, object string, valid Period, observed Date) Fact {
	return Fact{
		Subject:    EntityRef{Type: "Project", ID: "p"},
		Relation:   relation,
		Object:     EntityRef{Type: "Person", ID: object},
		Valid:      valid,
		ObservedAt: observed,
	}
}

func TestTimeline(t *testing.T) {
	type check struct {
		fact int
		at   Date
		want Certainty
	}

	for _, tc := range []struct {
		name   string
		facts  []Fact
		checks []check
	}{
		{
			"a manager replaces another",
			[]Fact{
				about("manager", "bob", Since(Year(2021)), Year(2022)),
				about("manager", "alice", Period{}, Year(2019)),
			},
			[]check{
				{1, Year(2019), Certain}, {1, Year(2020), Possible}, {1, Year(2021), Possible}, {1, Year(2022), No},
				{0, Year(2020), No}, {0, Year(2021), Certain}, {0, Year(2022), Certain},
			},
		},
		{
			"the change is only known from two statements",
			[]Fact{
				about("manager", "alice", Period{}, Year(2015)),
				about("manager", "bob", Period{}, Year(2020)),
			},
			[]check{
				{0, Year(2017), Possible}, {0, Year(2021), No},
				{1, Year(2014), No}, {1, Year(2017), Possible}, {1, Year(2030), Possible},
			},
		},
		{
			"a manager comes back",
			[]Fact{
				about("manager", "alice", Period{}, Year(2015)),
				about("manager", "bob", Period{}, Year(2017)),
				about("manager", "alice", Period{}, Year(2019)),
			},
			[]check{{0, Year(2018), No}, {1, Year(2020), No}, {2, Year(2016), No}, {2, Year(2020), Possible}},
		},
		{
			"contradictions are kept",
			[]Fact{
				about("manager", "alice", Since(Year(2010)), Year(2020)),
				about("manager", "bob", Since(Year(2015)), Year(2020)),
			},
			[]check{{0, Year(2018), Certain}, {1, Year(2018), Certain}},
		},
		{
			"undated facts have no order",
			[]Fact{
				about("manager", "alice", Period{}, Date{}),
				about("manager", "bob", Since(Year(2015)), Year(2020)),
			},
			[]check{{0, Year(2018), Possible}, {1, Year(2018), Certain}},
		},
		{
			"another value ends nothing in a relation with several",
			[]Fact{
				about("uses", "postgresql", Period{}, Year(2015)),
				about("uses", "oracle", Since(Year(2018)), Year(2020)),
			},
			[]check{{0, Year(2022), Possible}, {1, Year(2017), No}},
		},
		{
			"an explicit end does",
			[]Fact{
				about("uses", "postgresql", Period{}, Year(2015)),
				about("uses", "postgresql", Until(Year(2018)), Year(2020)),
				about("uses", "postgresql", Period{}, Year(2023)),
				about("uses", "oracle", Period{}, Year(2015)),
			},
			[]check{
				{0, Year(2018), Possible}, {0, Year(2019), No},
				// Stated again later: it was taken up again.
				{2, Year(2017), No}, {2, Year(2023), Certain},
				{3, Year(2019), Possible},
			},
		},
	} {
		timeline := timelineSchema(t).Timeline(tc.facts)
		for _, check := range tc.checks {
			if got := timeline[check.fact].When.At(check.at); got != check.want {
				t.Errorf("%s: fact %d at %s: expected %s, got %s", tc.name, check.fact, check.at, check.want, got)
			}
		}
	}
}

// TestTimelineNeverLies draws the true history of a project, states parts of it
// as documents would, and checks what the timeline says against the truth:
// whatever is missing, Certain must be true and No must be false.
func TestTimelineNeverLies(t *testing.T) {
	schema := timelineSchema(t)
	rng := rand.New(rand.NewPCG(1, 2))
	origin := time.Date(2010, time.January, 1, 0, 0, 0, 0, time.UTC)

	// episode is a true, uninterrupted period: [start, end[.
	type episode struct {
		object     string
		start, end time.Time
	}

	blur := func(at time.Time) Date {
		switch rng.IntN(3) {
		case 0:
			return Year(at.Year())
		case 1:
			return Month(at.Year(), at.Month())
		default:
			return Day(at.Year(), at.Month(), at.Day())
		}
	}

	within := func(e episode) time.Time {
		return e.start.Add(time.Duration(rng.Int64N(int64(e.end.Sub(e.start)))))
	}

	counts := map[Certainty]int{}

	for range 3000 {
		relation := []string{"manager", "uses"}[rng.IntN(2)]

		var episodes []episode
		at := origin
		for range 1 + rng.IntN(4) {
			start := at.Add(time.Duration(rng.IntN(300)) * 24 * time.Hour)
			end := start.Add(time.Duration(1+rng.IntN(900)) * 24 * time.Hour)
			object := string(rune('a' + rng.IntN(3)))
			// Two adjoining episodes of the same object would be a single one.
			if n := len(episodes); n > 0 && episodes[n-1].object == object {
				start, end = start.Add(24*time.Hour), end.Add(24*time.Hour)
			}
			episodes = append(episodes, episode{object, start, end})
			at = end
		}

		var facts []Fact
		var truths []episode
		for range 1 + rng.IntN(6) {
			e := episodes[rng.IntN(len(episodes))]

			var valid Period
			observed := within(e)

			switch rng.IntN(5) {
			case 0: // Stated while true.
			case 1:
				valid = Since(blur(e.start))
			case 2:
				valid, observed = Until(blur(e.end.Add(-tick))), e.end.Add(time.Duration(rng.IntN(900))*24*time.Hour)
			case 3:
				valid = Between(blur(e.start), blur(e.end.Add(-tick)))
			case 4:
				valid = Period{From: blur(e.start)}
			}

			fact := about(relation, e.object, valid, blur(observed))
			if rng.IntN(4) == 0 {
				fact.ObservedAt = Date{}
			}
			if err := fact.Valid.Validate(); err != nil {
				t.Fatalf("a true period is refused: %+v", err)
			}

			facts, truths = append(facts, fact), append(truths, e)
		}

		for i, dated := range schema.Timeline(facts) {
			for range 20 {
				date := blur(origin.Add(time.Duration(rng.IntN(4500)) * 24 * time.Hour))
				truth := truths[i].start.Before(date.End()) && truths[i].end.After(date.Start())

				got := dated.When.At(date)
				counts[got]++

				if got == Certain && !truth || got == No && truth {
					t.Fatalf("%s %s, stated valid %+v on %q: %s at %s, but it was true from %s to %s\nfacts: %+v",
						relation, truths[i].object, facts[i].Valid, facts[i].ObservedAt, got, date, truths[i].start, truths[i].end, facts)
				}
			}
		}
	}

	// Answering "possible" to everything would never lie either.
	for _, certainty := range []Certainty{No, Possible, Certain} {
		if counts[certainty] < 10000 {
			t.Errorf("%s: only %d answers", certainty, counts[certainty])
		}
	}
}

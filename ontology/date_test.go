package ontology

import (
	"testing"
	"time"

	"github.com/pkg/errors"
)

func TestParseDate(t *testing.T) {
	for value, want := range map[string]Date{
		"2014":                      Year(2014),
		"2014-09":                   Month(2014, time.September),
		"2014-09-03":                Day(2014, time.September, 3),
		"2014-09-03T10:00:00+02:00": Instant(time.Date(2014, time.September, 3, 8, 0, 0, 0, time.UTC)),
	} {
		got, err := ParseDate(value)
		if err != nil {
			t.Errorf("ParseDate(%q): unexpected error: %+v", value, err)
			continue
		}
		if !got.Equal(want) {
			t.Errorf("ParseDate(%q): expected %s, got %s", value, want, got)
		}
		if again, err := ParseDate(got.String()); err != nil || !again.Equal(got) {
			t.Errorf("ParseDate(%q): %q does not read back: %s, %v", value, got.String(), again, err)
		}
	}

	for _, value := range []string{"", "14", "2014-13", "2023-02-30", "03/04/2024", "en cours"} {
		if got, err := ParseDate(value); !errors.Is(err, ErrInvalidDate) {
			t.Errorf("ParseDate(%q): expected ErrInvalidDate, got %s, %v", value, got, err)
		}
	}
}

func TestParseDateLayout(t *testing.T) {
	for _, tc := range []struct {
		layout, value string
		want          Date
	}{
		{"02/01/2006", "03/04/2024", Day(2024, time.April, 3)},
		{"01/2006", "04/2024", Month(2024, time.April)},
		{"January 2006", "April 2024", Month(2024, time.April)},
		// The weekday does not give the day of the month.
		{"Mon, January 2006", "Wed, April 2024", Month(2024, time.April)},
		{"02/01/2006 15:04", "03/04/2024 10:30", Instant(time.Date(2024, time.April, 3, 10, 30, 0, 0, time.UTC))},
	} {
		got, err := ParseDateLayout(tc.layout, tc.value)
		if err != nil {
			t.Errorf("%q: unexpected error: %+v", tc.layout, err)
			continue
		}
		if !got.Equal(tc.want) {
			t.Errorf("%q: expected %s, got %s", tc.layout, tc.want, got)
		}
	}

	// "02/01" would silently date everything of year 0, and "2006 02" of January.
	for _, layout := range []string{"02/01", "2006 02", "15:04", "", "2006 15:04"} {
		if err := ValidateDateLayout(layout); !errors.Is(err, ErrInvalidDate) {
			t.Errorf("ValidateDateLayout(%q): expected ErrInvalidDate, got %v", layout, err)
		}
	}
}

func TestDateCoversItsPrecision(t *testing.T) {
	for _, tc := range []struct {
		date Date
		end  time.Time
	}{
		{Year(2024), time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)},
		{Month(2024, time.February), time.Date(2024, time.March, 1, 0, 0, 0, 0, time.UTC)},
		{Day(2024, time.February, 29), time.Date(2024, time.March, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if !tc.date.End().Equal(tc.end) {
			t.Errorf("%s: expected to end at %s, got %s", tc.date, tc.end, tc.date.End())
		}
	}
}

func TestPeriodValidate(t *testing.T) {
	for _, period := range []Period{
		{}, Since(Year(2014)), Until(Year(2019)), On(Year(2019)), {Ongoing: true},
		// The end is less precise than the start, and may well come after it.
		Between(Month(2019, time.June), Year(2019)),
	} {
		if err := period.Validate(); err != nil {
			t.Errorf("%+v: unexpected error: %+v", period, err)
		}
	}

	for _, period := range []Period{
		Between(Year(2019), Year(2018)),
		{To: Year(2019), Ongoing: true},
	} {
		if err := period.Validate(); !errors.Is(err, ErrInvalidPeriod) {
			t.Errorf("%+v: expected ErrInvalidPeriod, got %v", period, err)
		}
	}
}

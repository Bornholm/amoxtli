package ontology

import (
	"time"

	"github.com/pkg/errors"
)

// ErrInvalidDate is returned for a text that is not a date in the expected
// layout. Wrapped errors match it with errors.Is.
var ErrInvalidDate = errors.New("invalid date")

// Precision is how finely a Date is known.
type Precision int

const (
	// PrecisionUnknown is the precision of the zero Date.
	PrecisionUnknown Precision = iota
	PrecisionYear
	PrecisionMonth
	PrecisionDay
	PrecisionInstant
)

// Date is a date known with a given precision: "2014" is the whole year, not
// its first day. The zero value is the unknown date.
//
// Years, months and days are those of the UTC calendar: a document gives no
// time zone along with "3 April 2024".
type Date struct {
	start     time.Time
	precision Precision
}

// Year returns the date covering a whole year.
func Year(year int) Date {
	return Date{start: time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC), precision: PrecisionYear}
}

// Month returns the date covering a whole month.
func Month(year int, month time.Month) Date {
	return Date{start: time.Date(year, month, 1, 0, 0, 0, 0, time.UTC), precision: PrecisionMonth}
}

// Day returns the date covering a whole day.
func Day(year int, month time.Month, day int) Date {
	return Date{start: time.Date(year, month, day, 0, 0, 0, 0, time.UTC), precision: PrecisionDay}
}

// Instant returns the date of an exact moment.
func Instant(t time.Time) Date {
	// Round strips the monotonic clock reading, which would make two equal
	// instants differ.
	return Date{start: t.Round(0).UTC(), precision: PrecisionInstant}
}

// isoLayouts are the layouts of ParseDate, by decreasing length.
var isoLayouts = []string{time.RFC3339, time.DateOnly, "2006-01", "2006"}

// ParseDate reads an ISO 8601 date: "2014", "2014-09", "2014-09-03" or an
// RFC 3339 instant.
func ParseDate(value string) (Date, error) {
	for _, layout := range isoLayouts {
		if date, err := ParseDateLayout(layout, value); err == nil {
			return date, nil
		}
	}

	return Date{}, errors.Wrapf(ErrInvalidDate, "%q (expected YYYY, YYYY-MM, YYYY-MM-DD or RFC 3339)", value)
}

// ParseDateLayout reads a date in a layout of the time package. The precision
// is that of the layout: "01/2006" gives a month, "02/01/2006" a day. A layout
// with a time but no zone reads it as UTC.
func ParseDateLayout(layout, value string) (Date, error) {
	precision, err := layoutPrecision(layout)
	if err != nil {
		return Date{}, errors.WithStack(err)
	}

	t, err := time.Parse(layout, value)
	if err != nil {
		return Date{}, errors.Wrapf(ErrInvalidDate, "%q (expected layout %q)", value, layout)
	}

	switch precision {
	case PrecisionYear:
		return Year(t.Year()), nil
	case PrecisionMonth:
		return Month(t.Year(), t.Month()), nil
	case PrecisionDay:
		return Day(t.Year(), t.Month(), t.Day()), nil
	default:
		return Instant(t), nil
	}
}

// ValidateDateLayout reports whether a layout gives at least a year, and no
// unit without the larger ones.
func ValidateDateLayout(layout string) error {
	_, err := layoutPrecision(layout)
	return errors.WithStack(err)
}

// layoutPrecision finds the finest unit a layout carries by reading back a
// date none of whose units is the default one.
func layoutPrecision(layout string) (Precision, error) {
	probe := time.Date(2003, time.July, 17, 9, 41, 23, 0, time.UTC)

	read, err := time.Parse(layout, probe.Format(layout))
	if err != nil {
		return PrecisionUnknown, errors.Wrapf(ErrInvalidDate, "layout %q cannot be read back", layout)
	}

	year, month, day := read.Year() == probe.Year(), read.Month() == probe.Month(), read.Day() == probe.Day()
	clock := read.Hour() != 0 || read.Minute() != 0 || read.Second() != 0

	switch {
	case year && month && day && clock:
		return PrecisionInstant, nil
	case year && month && day:
		return PrecisionDay, nil
	case year && month && !day && !clock:
		return PrecisionMonth, nil
	case year && !month && !day && !clock:
		return PrecisionYear, nil
	default:
		return PrecisionUnknown, errors.Wrapf(ErrInvalidDate, "layout %q must hold a year, and every unit larger than its smallest one", layout)
	}
}

// IsZero reports whether the date is unknown.
func (d Date) IsZero() bool {
	return d.precision == PrecisionUnknown
}

// Precision returns how finely the date is known.
func (d Date) Precision() Precision {
	return d.precision
}

// Start returns the first instant the date covers.
func (d Date) Start() time.Time {
	return d.start
}

// End returns the instant right after the last one the date covers.
func (d Date) End() time.Time {
	switch d.precision {
	case PrecisionYear:
		return d.start.AddDate(1, 0, 0)
	case PrecisionMonth:
		return d.start.AddDate(0, 1, 0)
	case PrecisionDay:
		return d.start.AddDate(0, 0, 1)
	case PrecisionInstant:
		return d.start.Add(tick)
	default:
		return d.start
	}
}

// Equal reports whether both dates cover the same moment with the same
// precision.
func (d Date) Equal(other Date) bool {
	return d.precision == other.precision && d.start.Equal(other.start)
}

// String renders the date in the ISO 8601 form ParseDate reads, and the unknown
// date as an empty string.
func (d Date) String() string {
	switch d.precision {
	case PrecisionYear:
		return d.start.Format("2006")
	case PrecisionMonth:
		return d.start.Format("2006-01")
	case PrecisionDay:
		return d.start.Format(time.DateOnly)
	case PrecisionInstant:
		return d.start.Format(time.RFC3339Nano)
	default:
		return ""
	}
}

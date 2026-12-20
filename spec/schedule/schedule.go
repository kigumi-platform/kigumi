// Package schedule reads the spec of a Schedule entity and says when it is
// active, so every plugin that reads schedules agrees, and the catalog
// checks them with the same code. The schema, catalog/kinds/schedule.yml,
// says what a spec may hold; New says what it means. Times of day, days and
// dates are in the schedule's timezone, from the time zone database built
// in, so a schedule means the same wherever it is read.
package schedule

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the same zones on every host

	kspec "kigumi.sadman.xyz/kigumi/spec"
)

// spec is a Schedule entity's spec as catalog.v1 answers it. owner is the
// catalog's, not the schedule's meaning, and left out.
type spec struct {
	Timezone    string           `json:"timezone"`
	Type        *string          `json:"type,omitempty"`
	Intervals   []intervalSpec   `json:"intervals,omitempty"`
	Periods     []periodSpec     `json:"periods,omitempty"`
	Recurrences []recurrenceSpec `json:"recurrences,omitempty"`
}

// intervalSpec is one recurring time, as Alertmanager's time intervals: it
// matches when all the fields it has match.
type intervalSpec struct {
	Times       []timeRange `json:"times,omitempty"`
	Weekdays    []string    `json:"weekdays,omitempty"`
	DaysOfMonth []rangeText `json:"daysOfMonth,omitempty"`
	Months      []rangeText `json:"months,omitempty"`
	Years       []rangeText `json:"years,omitempty"`
}

// timeRange is a time of day from Start, included, to End, not, as HH:MM.
type timeRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// rangeText is a range, start:end, or one value, as written; a number is
// read as its digits.
type rangeText string

// UnmarshalJSON reads a string or a whole number.
func (r *rangeText) UnmarshalJSON(b []byte) error {
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		*r = rangeText(n.String())
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("want a range such as \"1:5\" or a number")
	}
	*r = rangeText(s)
	return nil
}

// periodSpec is one one-off time, from Start to End, each a date or a time.
type periodSpec struct {
	Start string `json:"start"`
	End   string `json:"end,omitempty"`
	Title string `json:"title,omitempty"`
}

// Problem is one way a spec cannot be used: the field, such as
// intervals[0].weekdays[1], and what is wrong.
type Problem struct {
	Field   string
	Message string
}

func (p Problem) String() string { return p.Field + ": " + p.Message }

// Problems are every way a spec cannot be used.
type Problems []Problem

func (ps Problems) Error() string {
	s := make([]string, len(ps))
	for i, p := range ps {
		s[i] = p.String()
	}
	return strings.Join(s, "; ")
}

// Schedule is a spec ready to ask.
type Schedule struct {
	loc         *time.Location
	typ         string
	intervals   []interval
	periods     []period
	recurrences []*recurrence
}

type interval struct {
	times              [][2]int // minutes of the day, [start, end)
	weekdays           [][2]int // time.Weekday
	days, months, year [][2]int
}

type period struct {
	start, end time.Time // [start, end)
	title      string
	allDay     bool // from dates, whole days
}

// typePattern is what a type is, as the kind's schema says.
var typePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// fields are the fields of each object in a spec, by where it is; any
// other is a mistake that would change what the schedule means, such as
// weekday for weekdays, which would match every day.
var fields = map[string][]string{
	"intervals":   {"times", "weekdays", "daysOfMonth", "months", "years"},
	"times":       {"start", "end"},
	"periods":     {"start", "end", "title"},
	"recurrences": {"every", "weekdays", "nth", "daysOfMonth", "months", "start", "end", "until", "count", "except", "title"},
	"every":       {"days", "weeks", "months", "years"},
}

// Parse reads a Schedule entity's spec, as catalog.v1 answers it, or
// answers its Problems: a schedule with any is not used at all, rather
// than used other than written.
func Parse(m map[string]any) (*Schedule, error) {
	var ps Problems
	bad := func(field, format string, a ...any) { ps = append(ps, Problem{field, fmt.Sprintf(format, a...)}) }
	unknown := func(at, of string, v any) {
		o, ok := v.(map[string]any)
		if !ok {
			return
		}
		for _, k := range sortedKeys(o) {
			if !slices.Contains(fields[of], k) {
				bad(at+"."+k, "is not a field; want %s", strings.Join(fields[of], ", "))
			}
		}
	}
	for i, in := range list(m["intervals"]) {
		at := fmt.Sprintf("intervals[%d]", i)
		unknown(at, "intervals", in)
		if o, ok := in.(map[string]any); ok {
			for j, t := range list(o["times"]) {
				unknown(fmt.Sprintf("%s.times[%d]", at, j), "times", t)
			}
		}
	}
	for i, p := range list(m["periods"]) {
		unknown(fmt.Sprintf("periods[%d]", i), "periods", p)
	}
	for i, r := range list(m["recurrences"]) {
		at := fmt.Sprintf("recurrences[%d]", i)
		unknown(at, "recurrences", r)
		if o, ok := r.(map[string]any); ok {
			unknown(at+".every", "every", o["every"])
		}
	}
	var sp spec
	b, err := json.Marshal(m)
	if err == nil {
		err = json.Unmarshal(b, &sp)
	}
	if err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			bad(te.Field, "want %s, not %s", te.Type.String(), te.Value)
		} else {
			bad("", "%v", err)
		}
	}
	if len(ps) > 0 {
		return nil, ps
	}
	return compile(sp)
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// compile turns a spec into a schedule, or answers its problems.
func compile(spec spec) (*Schedule, error) {
	var ps Problems
	bad := func(field, format string, a ...any) { ps = append(ps, Problem{field, fmt.Sprintf(format, a...)}) }
	s := &Schedule{}
	if spec.Type != nil {
		s.typ = *spec.Type
		if !typePattern.MatchString(s.typ) {
			bad("type", "%q is not a type: lower case letters, digits and dashes, such as holidays or business-hours", s.typ)
		}
	}
	switch tz := spec.Timezone; {
	case tz == "":
		bad("timezone", "is missing: name an IANA time zone, such as Asia/Tokyo or UTC")
	case tz == "Local":
		bad("timezone", "Local depends on the host; name an IANA time zone, such as Asia/Tokyo or UTC")
	case kspec.CheckTimezone(tz) != nil:
		bad("timezone", "%q is not an IANA time zone, such as Asia/Tokyo or UTC", tz)
	default:
		s.loc, _ = time.LoadLocation(tz)
	}
	for i, in := range spec.Intervals {
		at := fmt.Sprintf("intervals[%d]", i)
		var x interval
		for j, t := range in.Times {
			f := fmt.Sprintf("%s.times[%d]", at, j)
			start, ok1 := minuteOf(t.Start)
			end, ok2 := minuteOf(t.End)
			switch {
			case !ok1:
				bad(f+".start", "%q is not a time of day, HH:MM", t.Start)
			case !ok2:
				bad(f+".end", "%q is not a time of day, HH:MM, up to 24:00", t.End)
			case start == 24*60:
				bad(f+".start", "24:00 is the end of a day; start at 00:00")
			case start >= end:
				bad(f, "%s-%s ends before it starts; a range never crosses midnight, so write two, %s-24:00 and 00:00-%s", t.Start, t.End, t.Start, t.End)
			default:
				x.times = append(x.times, [2]int{start, end})
			}
		}
		for j, w := range in.Weekdays {
			f := fmt.Sprintf("%s.weekdays[%d]", at, j)
			r, err := parseRange(w, weekdayOf)
			switch {
			case err != nil:
				bad(f, "%v", err)
			case r[0] > r[1]:
				bad(f, "%q ends before it starts; weeks run sunday to saturday, so write two ranges, such as saturday and sunday", w)
			default:
				x.weekdays = append(x.weekdays, r)
			}
		}
		for j, d := range in.DaysOfMonth {
			f := fmt.Sprintf("%s.daysOfMonth[%d]", at, j)
			r, err := parseRange(string(d), dayOf)
			switch {
			case err != nil:
				bad(f, "%v", err)
			case r[0]*r[1] > 0 && r[0] > r[1]:
				bad(f, "%q ends before it starts", d)
			default:
				x.days = append(x.days, r)
			}
		}
		for j, m := range in.Months {
			f := fmt.Sprintf("%s.months[%d]", at, j)
			r, err := parseRange(string(m), monthOf)
			switch {
			case err != nil:
				bad(f, "%v", err)
			case r[0] > r[1]:
				bad(f, "%q ends before it starts; write two ranges, such as november:december and january:february", m)
			default:
				x.months = append(x.months, r)
			}
		}
		for j, y := range in.Years {
			f := fmt.Sprintf("%s.years[%d]", at, j)
			r, err := parseRange(string(y), yearOf)
			switch {
			case err != nil:
				bad(f, "%v", err)
			case r[0] > r[1]:
				bad(f, "%q ends before it starts", y)
			default:
				x.year = append(x.year, r)
			}
		}
		s.intervals = append(s.intervals, x)
	}
	for i, p := range spec.Periods {
		at := fmt.Sprintf("periods[%d]", i)
		if s.loc == nil {
			break // read in a zone that is not known
		}
		start, startDate, ok := instant(p.Start, s.loc)
		if !ok {
			bad(at+".start", "%q is not a date, 2027-01-01, or a time, 2027-01-01T22:00", p.Start)
			continue
		}
		var end time.Time
		allDay := startDate
		switch {
		case p.End == "" && startDate:
			end = start.AddDate(0, 0, 1)
		case p.End == "":
			bad(at+".end", "is missing: a period that starts at a time needs one")
			continue
		default:
			e, endDate, ok := instant(p.End, s.loc)
			if !ok {
				bad(at+".end", "%q is not a date, 2027-01-01, or a time, 2027-01-01T22:00", p.End)
				continue
			}
			if endDate {
				e = e.AddDate(0, 0, 1) // to the end of its day
			}
			end, allDay = e, allDay && endDate
		}
		if !end.After(start) {
			bad(at, "ends at %s, before it starts", p.End)
			continue
		}
		s.periods = append(s.periods, period{start, end, p.Title, allDay})
	}
	for i, r := range spec.Recurrences {
		if x, ok := compileRecurrence(r, fmt.Sprintf("recurrences[%d]", i), s.loc, bad); ok {
			s.recurrences = append(s.recurrences, x)
		}
	}
	if len(ps) > 0 {
		return nil, ps
	}
	return s, nil
}

// Active reports whether the schedule is active at t: in any interval,
// period or occurrence of a recurrence.
func (s *Schedule) Active(t time.Time) bool {
	for _, p := range s.periods {
		if !t.Before(p.start) && t.Before(p.end) {
			return true
		}
	}
	for _, r := range s.recurrences {
		in := false
		r.each(t.Add(-r.length), t.Add(time.Nanosecond), func(_, end time.Time) bool {
			in = end.After(t)
			return !in
		})
		if in {
			return true
		}
	}
	t = t.In(s.loc)
	for _, in := range s.intervals {
		if in.matches(t) {
			return true
		}
	}
	return false
}

// Type answers what kind of schedule it is, such as holidays, or "".
func (s *Schedule) Type() string { return s.typ }

// Location answers the schedule's time zone.
func (s *Schedule) Location() *time.Location { return s.loc }

// MaxSpanRange is the longest range Spans answers for; a longer one is cut
// to it.
const MaxSpanRange = 2 * 366 * 24 * time.Hour

// Span is a time the schedule is active: from an interval, the times of one
// day it matches, joined with those it touches; or a period or an
// occurrence of a recurrence, with its title.
// AllDay is whole days in the schedule's zone, from dates or an interval
// without times.
type Span struct {
	Start, End time.Time // [Start, End), in the schedule's zone
	Title      string
	AllDay     bool
}

// Spans answers when the schedule is active in [from, to), in order of
// start: each period and occurrence that overlaps it, and the intervals'
// times, cut to the range. Up to MaxSpanRange after from.
func (s *Schedule) Spans(from, to time.Time) []Span {
	if to.Sub(from) > MaxSpanRange {
		to = from.Add(MaxSpanRange)
	}
	var out []Span
	clip := func(sp Span) {
		if sp.Start.Before(from) {
			sp.Start = from.In(s.loc)
		}
		if sp.End.After(to) {
			sp.End = to.In(s.loc)
		}
		if sp.Start.Before(sp.End) {
			out = append(out, sp)
		}
	}
	for _, p := range s.periods {
		clip(Span{p.start.In(s.loc), p.end.In(s.loc), p.title, p.allDay})
	}
	for _, r := range s.recurrences {
		r.each(from.Add(-r.length), to, func(start, end time.Time) bool {
			clip(Span{start, end, r.title, r.allDay})
			return true
		})
	}
	// The intervals' times, day by day in the zone, joined where they meet.
	var run *Span
	f := from.In(s.loc)
	for day := time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, s.loc); day.Before(to); day = day.AddDate(0, 0, 1) {
		for _, r := range s.dayTimes(day) {
			start := time.Date(day.Year(), day.Month(), day.Day(), 0, r[0], 0, 0, s.loc)
			end := time.Date(day.Year(), day.Month(), day.Day(), 0, r[1], 0, 0, s.loc)
			allDay := r[0] == 0 && r[1] == 24*60
			switch {
			case run != nil && !start.After(run.End):
				if end.After(run.End) {
					run.End = end
				}
				run.AllDay = run.AllDay && allDay
			default:
				if run != nil {
					clip(*run)
				}
				run = &Span{Start: start, End: end, AllDay: allDay}
			}
		}
	}
	if run != nil {
		clip(*run)
	}
	slices.SortStableFunc(out, func(a, b Span) int { return a.Start.Compare(b.Start) })
	return out
}

// DaySpans answers the spans a calendar shows for [from, to): Spans over
// the whole days, in the schedule's zone, that the range touches, so a
// whole-day span keeps its dates and a time its own start and end; spans
// that end by from or start at or after to are left out.
func (s *Schedule) DaySpans(from, to time.Time) []Span {
	day := func(t time.Time) time.Time {
		t = t.In(s.loc)
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, s.loc)
	}
	f, t := day(from), day(to)
	if t.Before(to) {
		t = t.AddDate(0, 0, 1)
	}
	return slices.DeleteFunc(s.Spans(f, t), func(sp Span) bool {
		return !sp.End.After(from) || !sp.Start.Before(to)
	})
}

// dayTimes answers the times of day, in minutes, the intervals match on
// day, in order of start: [0, 1440) for an interval without times.
func (s *Schedule) dayTimes(day time.Time) [][2]int {
	var rs [][2]int
	for _, in := range s.intervals {
		switch {
		case !in.matchesDay(day):
		case len(in.times) == 0:
			rs = append(rs, [2]int{0, 24 * 60})
		default:
			rs = append(rs, in.times...)
		}
	}
	slices.SortFunc(rs, func(a, b [2]int) int { return a[0] - b[0] })
	return rs
}

func (in interval) matches(t time.Time) bool {
	minute := t.Hour()*60 + t.Minute()
	if len(in.times) > 0 && !anyRange(in.times, func(r [2]int) bool { return r[0] <= minute && minute < r[1] }) {
		return false
	}
	return in.matchesDay(t)
}

// matchesDay reports whether the interval's days match t's day.
func (in interval) matchesDay(t time.Time) bool {
	if len(in.weekdays) > 0 && !anyRange(in.weekdays, between(int(t.Weekday()))) {
		return false
	}
	if len(in.days) > 0 {
		last := time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
		day := t.Day()
		if !anyRange(in.days, func(r [2]int) bool {
			return between(day)([2]int{dayIn(r[0], last), dayIn(r[1], last)})
		}) {
			return false
		}
	}
	if len(in.months) > 0 && !anyRange(in.months, between(int(t.Month()))) {
		return false
	}
	if len(in.year) > 0 && !anyRange(in.year, between(t.Year())) {
		return false
	}
	return true
}

func anyRange(rs [][2]int, f func([2]int) bool) bool {
	for _, r := range rs {
		if f(r) {
			return true
		}
	}
	return false
}

func between(v int) func([2]int) bool {
	return func(r [2]int) bool { return r[0] <= v && v <= r[1] }
}

// dayIn answers day d of a month of last days, d counting back from the
// end when below zero, as Alertmanager: 31 is no day of April, and -31
// before its first.
func dayIn(d, last int) int {
	if d < 0 {
		return last + d + 1
	}
	return d
}

// parseRange reads start:end or one value with one, which answers the
// value or an error.
func parseRange(s string, one func(string) (int, error)) ([2]int, error) {
	a, b, isRange := strings.Cut(s, ":")
	start, err := one(a)
	if err != nil {
		return [2]int{}, err
	}
	if !isRange {
		return [2]int{start, start}, nil
	}
	end, err := one(b)
	if err != nil {
		return [2]int{}, err
	}
	return [2]int{start, end}, nil
}

var weekdays = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}

func weekdayOf(s string) (int, error) {
	for i, w := range weekdays {
		if s == w {
			return i, nil
		}
	}
	return 0, fmt.Errorf("%q is not a weekday, such as monday", s)
}

var months = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"}

func monthOf(s string) (int, error) {
	for i, m := range months {
		if s == m {
			return i + 1, nil
		}
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= 12 && s == strconv.Itoa(n) {
		return n, nil
	}
	return 0, fmt.Errorf("%q is not a month, such as january or 1 to 12", s)
}

func dayOf(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil && n != 0 && n >= -31 && n <= 31 && s == strconv.Itoa(n) {
		return n, nil
	}
	return 0, fmt.Errorf("%q is not a day of the month, 1 to 31 or -1 to -31", s)
}

func yearOf(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil && len(s) == 4 && n >= 1000 {
		return n, nil
	}
	return 0, fmt.Errorf("%q is not a year, such as 2027", s)
}

// minuteOf reads HH:MM, up to 24:00, as minutes of the day.
func minuteOf(s string) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	h, err1 := strconv.Atoi(s[:2])
	m, err2 := strconv.Atoi(s[3:])
	if err1 != nil || err2 != nil || h < 0 || m < 0 || m > 59 || h > 24 || h == 24 && m != 0 {
		return 0, false
	}
	return h*60 + m, true
}

// instant reads a date, a time in loc or a time with its offset; date says
// it was a date, its start in loc.
func instant(s string, loc *time.Location) (t time.Time, date bool, ok bool) {
	if t, err := time.ParseInLocation(time.DateOnly, s, loc); err == nil {
		return t, true, true
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, false, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04Z07:00", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, false, true
		}
	}
	return time.Time{}, false, false
}

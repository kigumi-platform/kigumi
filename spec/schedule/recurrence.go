package schedule

import (
	"fmt"
	"time"
)

// recurrenceSpec is one repeating time, every so many days, weeks, months or
// years from Start, on the days its fields keep, each as long as Start to
// End.
type recurrenceSpec struct {
	Every       *everySpec  `json:"every"`
	Weekdays    []string    `json:"weekdays,omitempty"`
	Nth         []int       `json:"nth,omitempty"`
	DaysOfMonth []rangeText `json:"daysOfMonth,omitempty"`
	Months      []rangeText `json:"months,omitempty"`
	Start       string      `json:"start"`
	End         string      `json:"end,omitempty"`
	Until       string      `json:"until,omitempty"`
	Count       *int        `json:"count,omitempty"`
	Except      []string    `json:"except,omitempty"`
	Title       string      `json:"title,omitempty"`
}

// everySpec is how often: exactly one unit, with how many of it.
type everySpec struct {
	Days   int `json:"days,omitempty"`
	Weeks  int `json:"weeks,omitempty"`
	Months int `json:"months,omitempty"`
	Years  int `json:"years,omitempty"`
}

const (
	maxEvery  = 1000
	maxCount  = 10000
	maxNth    = 5
	maxLength = 366 * 24 * time.Hour
	// horizon is how far from its start a recurrence is looked through for
	// an occurrence: the Gregorian calendar repeats every 400 years, so one
	// with none in them has none at all.
	horizon = 400
)

type unit int

const (
	unitDays unit = iota
	unitWeeks
	unitMonths
	unitYears
)

// recurrence is a recurrenceSpec ready to ask.
type recurrence struct {
	unit     unit
	n        int
	weekdays [][2]int
	nth      []int
	days     [][2]int
	months   [][2]int
	first    time.Time // start, in the schedule's zone
	base     time.Time // the first day of the unit start is in: its day, Monday, the first of its month or year
	startSec int       // start's time of day, in seconds
	endDays  int       // an occurrence ends this many days after the day it starts
	endSec   int       // at this time of day, in seconds
	allDay   bool
	length   time.Duration // the longest an occurrence may be, to look back for one that covers a time
	until    time.Time     // no occurrence starts after it; zero for none
	except   map[string]bool
	title    string
}

// compileRecurrence reads r, or reports its problems with bad, at being
// the field it is.
func compileRecurrence(r recurrenceSpec, at string, loc *time.Location, bad func(field, format string, a ...any)) (*recurrence, bool) {
	ok := true
	fail := func(field, format string, a ...any) { bad(field, format, a...); ok = false }
	x := &recurrence{title: r.Title}
	switch e := r.Every; {
	case e == nil:
		fail(at+".every", "is missing: say how often, such as {weeks: 2}")
	default:
		set := 0
		for _, u := range []struct {
			n    int
			unit unit
			name string
		}{{e.Days, unitDays, "days"}, {e.Weeks, unitWeeks, "weeks"}, {e.Months, unitMonths, "months"}, {e.Years, unitYears, "years"}} {
			switch {
			case u.n == 0:
				continue
			case u.n < 1 || u.n > maxEvery:
				fail(at+".every."+u.name, "%d is not 1 to %d", u.n, maxEvery)
			}
			set++
			x.unit, x.n = u.unit, u.n
		}
		if set != 1 {
			fail(at+".every", "name one of days, weeks, months or years, such as {weeks: 2}")
		}
	}
	for j, w := range r.Weekdays {
		f := fmt.Sprintf("%s.weekdays[%d]", at, j)
		rg, err := parseRange(w, weekdayOf)
		switch {
		case err != nil:
			fail(f, "%v", err)
		case rg[0] > rg[1]:
			fail(f, "%q ends before it starts; weeks run sunday to saturday, so write two ranges, such as saturday and sunday", w)
		default:
			x.weekdays = append(x.weekdays, rg)
		}
	}
	for j, n := range r.Nth {
		f := fmt.Sprintf("%s.nth[%d]", at, j)
		switch {
		case n == 0 || n < -maxNth || n > maxNth:
			fail(f, "%d is not 1 to %d, or -1 to -%d counted back from the month's end", n, maxNth, maxNth)
		default:
			x.nth = append(x.nth, n)
		}
	}
	if len(r.Nth) > 0 {
		switch {
		case len(r.Weekdays) == 0:
			fail(at+".nth", "counts a weekday in its month: name the weekdays, such as weekdays: [friday] with nth: [-1] for the last Friday")
		case r.Every != nil && x.unit != unitMonths && x.unit != unitYears:
			fail(at+".nth", "counts a weekday in its month: use it with every months or years")
		}
	}
	for j, d := range r.DaysOfMonth {
		f := fmt.Sprintf("%s.daysOfMonth[%d]", at, j)
		rg, err := parseRange(string(d), dayOf)
		switch {
		case err != nil:
			fail(f, "%v", err)
		case rg[0]*rg[1] > 0 && rg[0] > rg[1]:
			fail(f, "%q ends before it starts", d)
		default:
			x.days = append(x.days, rg)
		}
	}
	for j, m := range r.Months {
		f := fmt.Sprintf("%s.months[%d]", at, j)
		rg, err := parseRange(string(m), monthOf)
		switch {
		case err != nil:
			fail(f, "%v", err)
		case rg[0] > rg[1]:
			fail(f, "%q ends before it starts; write two ranges, such as november:december and january:february", m)
		default:
			x.months = append(x.months, rg)
		}
	}
	if loc == nil {
		return nil, false // read in a zone that is not known
	}
	start, startDate, sok := instant(r.Start, loc)
	switch {
	case r.Start == "":
		fail(at+".start", "is missing: the first time it may be active, a date, 2027-01-01, or a time, 2027-01-01T15:00")
	case !sok:
		fail(at+".start", "%q is not a date, 2027-01-01, or a time, 2027-01-01T15:00", r.Start)
	}
	var end time.Time
	if sok {
		x.allDay = startDate
		switch {
		case r.End == "" && startDate:
			end = start.AddDate(0, 0, 1)
		case r.End == "":
			fail(at+".end", "is missing: a recurrence that starts at a time needs one, when its first time ends")
		default:
			e, endDate, eok := instant(r.End, loc)
			switch {
			case !eok:
				fail(at+".end", "%q is not a date, 2027-01-01, or a time, 2027-01-01T18:00", r.End)
			case endDate:
				e = e.AddDate(0, 0, 1) // to the end of its day
			}
			if eok {
				end, x.allDay = e, x.allDay && endDate
			}
		}
		switch {
		case end.IsZero():
		case !end.After(start):
			fail(at, "ends at %s, before it starts", r.End)
		case end.Sub(start) > maxLength:
			fail(at, "is longer than 366 days each time")
		}
	}
	if sok && !end.IsZero() {
		x.first = start.In(loc)
		day := startOfDay(x.first)
		x.startSec = clock(x.first)
		end = end.In(loc)
		x.endDays, x.endSec = civilDays(day, startOfDay(end)), clock(end)
		x.length = end.Sub(start) + 2*time.Hour // a summer time change makes one an hour longer, or half
		switch x.unit {
		case unitDays:
			x.base = day
		case unitWeeks:
			x.base = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
		case unitMonths:
			x.base = time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, loc)
		case unitYears:
			x.base = time.Date(day.Year(), 1, 1, 0, 0, 0, 0, loc)
		}
	}
	switch {
	case r.Until != "" && r.Count != nil:
		fail(at, "until and count together: end it one way")
	case r.Count != nil && (*r.Count < 1 || *r.Count > maxCount):
		fail(at+".count", "%d is not 1 to %d", *r.Count, maxCount)
	case r.Until != "":
		u, date, uok := instant(r.Until, loc)
		switch {
		case !uok:
			fail(at+".until", "%q is not a date, 2027-12-31, or a time, 2027-12-31T18:00", r.Until)
		case date:
			u = u.AddDate(0, 0, 1).Add(-time.Nanosecond) // to the end of its day
		}
		if uok && sok && u.Before(start) {
			fail(at+".until", "is before start")
		}
		x.until = u
	}
	x.except = map[string]bool{}
	exceptDays := map[int]time.Time{}
	for j, d := range r.Except {
		day, err := time.ParseInLocation(time.DateOnly, d, loc)
		if err != nil {
			fail(fmt.Sprintf("%s.except[%d]", at, j), "%q is not a date, 2027-01-01", d)
			continue
		}
		x.except[d] = true
		exceptDays[j] = day
	}
	if !ok || r.Every == nil {
		return nil, false
	}
	count := 0
	if r.Count != nil {
		count = *r.Count
	}
	// The first occurrence, and with count the start of the last.
	limit := x.first.AddDate(horizon, 0, 0)
	if !x.until.IsZero() && x.until.Before(limit) {
		limit = x.until.Add(time.Nanosecond)
	}
	except := x.except
	x.except = nil // count counts what except takes out
	n, last := 0, time.Time{}
	x.each(x.first, limit, func(s, _ time.Time) bool {
		n++
		last = s
		return n < max(count, 1)
	})
	if count > 0 && n > 0 {
		x.until = last
	}
	x.except = except
	for j := range r.Except {
		if day, ok := exceptDays[j]; ok && n > 0 && !x.on(day) {
			fail(fmt.Sprintf("%s.except[%d]", at, j), "%s is not a day it is on, so it takes nothing out", r.Except[j])
		}
	}
	kept := false
	x.each(x.first, limit, func(time.Time, time.Time) bool {
		kept = true
		return false
	})
	switch {
	case n == 0:
		fail(at, "never happens: no day from start matches all it names, such as daysOfMonth: [31] in months: [april]")
	case !kept:
		fail(at+".except", "takes out every occurrence, so it never happens")
	}
	return x, ok
}

// each calls yield with the start and end of each occurrence that starts in
// [from, to), in order, until yield answers false.
func (x *recurrence) each(from, to time.Time, yield func(start, end time.Time) bool) {
	if from.Before(x.first) {
		from = x.first
	}
	if !x.until.IsZero() && x.until.Before(to) {
		to = x.until.Add(time.Nanosecond)
	}
	if !from.Before(to) {
		return
	}
	loc := x.first.Location()
	k := x.periodOf(startOfDay(from.In(loc)))
	for ; ; k++ {
		p := x.period(k)
		if !p.Before(to) {
			return
		}
		for _, day := range x.daysIn(p) {
			s := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, x.startSec, 0, loc)
			if s.Before(from) || x.except[day.Format(time.DateOnly)] {
				continue
			}
			if !s.Before(to) {
				return
			}
			e := time.Date(day.Year(), day.Month(), day.Day()+x.endDays, 0, 0, x.endSec, 0, loc)
			if !yield(s, e) {
				return
			}
		}
	}
}

// on reports whether an occurrence starts on day, but for except.
func (x *recurrence) on(day time.Time) bool {
	found := false
	except := x.except
	x.except = nil
	x.each(day, day.AddDate(0, 0, 1), func(time.Time, time.Time) bool {
		found = true
		return false
	})
	x.except = except
	return found
}

// periodOf answers the index of the latest period that starts on or before
// day, 0 at the earliest.
func (x *recurrence) periodOf(day time.Time) int {
	var k int
	switch x.unit {
	case unitDays:
		k = civilDays(x.base, day) / x.n
	case unitWeeks:
		k = civilDays(x.base, day) / (7 * x.n)
	case unitMonths:
		k = ((day.Year()-x.base.Year())*12 + int(day.Month()-x.base.Month())) / x.n
	case unitYears:
		k = (day.Year() - x.base.Year()) / x.n
	}
	return max(k, 0)
}

// period answers the first day of period k.
func (x *recurrence) period(k int) time.Time {
	switch x.unit {
	case unitDays:
		return x.base.AddDate(0, 0, k*x.n)
	case unitWeeks:
		return x.base.AddDate(0, 0, 7*k*x.n)
	case unitMonths:
		return x.base.AddDate(0, k*x.n, 0)
	default:
		return x.base.AddDate(k*x.n, 0, 0)
	}
}

// daysIn answers the days of the period from p it is on, in order: the
// period's days its fields keep. A field it leaves out keeps every day,
// except that a unit takes start's day in it when no field says which:
// weeks its weekday, months its day of the month, years its month, and its
// day of the month too.
func (x *recurrence) daysIn(p time.Time) []time.Time {
	var end time.Time
	switch x.unit {
	case unitDays:
		end = p.AddDate(0, 0, 1)
	case unitWeeks:
		end = p.AddDate(0, 0, 7)
	case unitMonths:
		end = p.AddDate(0, 1, 0)
	default:
		end = p.AddDate(1, 0, 0)
	}
	byDay := len(x.weekdays) > 0 || len(x.days) > 0
	var out []time.Time
	for d := p; d.Before(end); d = d.AddDate(0, 0, 1) {
		switch {
		case x.unit == unitWeeks && len(x.weekdays) == 0 && d.Weekday() != x.first.Weekday():
		case x.unit == unitMonths && !byDay && d.Day() != x.first.Day():
		case x.unit == unitYears && len(x.months) == 0 && !byDay && (d.Month() != x.first.Month() || d.Day() != x.first.Day()):
		case x.unit == unitYears && len(x.months) > 0 && !byDay && d.Day() != x.first.Day():
		case len(x.months) > 0 && !anyRange(x.months, between(int(d.Month()))):
		case len(x.days) > 0 && !x.onDay(d):
		case len(x.weekdays) > 0 && !anyRange(x.weekdays, between(int(d.Weekday()))):
		case len(x.nth) > 0 && !x.onNth(d):
		default:
			out = append(out, d)
		}
	}
	return out
}

func (x *recurrence) onDay(d time.Time) bool {
	last := time.Date(d.Year(), d.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return anyRange(x.days, func(r [2]int) bool { return between(d.Day())([2]int{dayIn(r[0], last), dayIn(r[1], last)}) })
}

// onNth reports whether d is an nth of its weekday in its month: 1 the
// first, -1 the last.
func (x *recurrence) onNth(d time.Time) bool {
	last := time.Date(d.Year(), d.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	from, back := (d.Day()-1)/7+1, -((last-d.Day())/7 + 1)
	for _, n := range x.nth {
		if n == from || n == back {
			return true
		}
	}
	return false
}

// startOfDay answers the start of t's day, in t's zone.
func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// clock answers t's time of day, in seconds.
func clock(t time.Time) int { return t.Hour()*3600 + t.Minute()*60 + t.Second() }

// civilDays answers how many calendar days b is after a, whatever summer
// time does to the hours between.
func civilDays(a, b time.Time) int {
	ua := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	ub := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int((ub.Unix() - ua.Unix()) / 86400) // not Sub, which stops at 292 years
}

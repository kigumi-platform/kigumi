package schedule_test

import (
	"strings"
	"testing"
	"time"
)

func TestRecurrences(t *testing.T) {
	for _, c := range []struct {
		name, spec, from, to string
		want                 []string
	}{
		{
			"every second Friday, to midnight",
			`{timezone: Asia/Tokyo, recurrences: [{every: {weeks: 2}, weekdays: [friday], start: "2027-01-08T15:00", end: "2027-01-09T00:00", title: Release freeze}]}`,
			"2027-01-01T00:00:00+09:00", "2027-02-01T00:00:00+09:00",
			[]string{"2027-01-08T15:00:00+09:00/2027-01-09T00:00:00+09:00 Release freeze", "2027-01-22T15:00:00+09:00/2027-01-23T00:00:00+09:00 Release freeze"},
		},
		{
			"every two weeks on two days, from a Wednesday: the Monday before start is not one",
			`{timezone: UTC, recurrences: [{every: {weeks: 2}, weekdays: [monday, friday], start: 2027-01-06}]}`,
			"2027-01-01T00:00:00Z", "2027-01-25T00:00:00Z",
			[]string{"2027-01-08T00:00:00Z/2027-01-09T00:00:00Z all day", "2027-01-18T00:00:00Z/2027-01-19T00:00:00Z all day", "2027-01-22T00:00:00Z/2027-01-23T00:00:00Z all day"},
		},
		{
			"weeks run Monday to Sunday",
			`{timezone: UTC, recurrences: [{every: {weeks: 2}, weekdays: [sunday, friday], start: 2027-01-08}]}`,
			"2027-01-01T00:00:00Z", "2027-01-25T00:00:00Z",
			[]string{"2027-01-08T00:00:00Z/2027-01-09T00:00:00Z all day", "2027-01-10T00:00:00Z/2027-01-11T00:00:00Z all day", "2027-01-22T00:00:00Z/2027-01-23T00:00:00Z all day", "2027-01-24T00:00:00Z/2027-01-25T00:00:00Z all day"},
		},
		{
			"until a date takes the whole day",
			`{timezone: UTC, recurrences: [{every: {days: 1}, start: "2027-01-01T09:00", end: "2027-01-01T10:00", until: 2027-01-02}]}`,
			"2027-01-01T00:00:00Z", "2027-01-10T00:00:00Z",
			[]string{"2027-01-01T09:00:00Z/2027-01-01T10:00:00Z", "2027-01-02T09:00:00Z/2027-01-02T10:00:00Z"},
		},
		{
			"every week with no weekdays: start's",
			`{timezone: UTC, recurrences: [{every: {weeks: 1}, start: 2027-01-06}]}`,
			"2027-01-01T00:00:00Z", "2027-01-20T00:00:00Z",
			[]string{"2027-01-06T00:00:00Z/2027-01-07T00:00:00Z all day", "2027-01-13T00:00:00Z/2027-01-14T00:00:00Z all day"},
		},
		{
			"the last Saturday of each month, past midnight",
			`{timezone: UTC, recurrences: [{every: {months: 1}, weekdays: [saturday], nth: [-1], start: "2027-01-01T22:00", end: "2027-01-02T02:00"}]}`,
			"2027-01-01T00:00:00Z", "2027-04-01T00:00:00Z",
			[]string{"2027-01-30T22:00:00Z/2027-01-31T02:00:00Z", "2027-02-27T22:00:00Z/2027-02-28T02:00:00Z", "2027-03-27T22:00:00Z/2027-03-28T02:00:00Z"},
		},
		{
			"every quarter, five days, until a date",
			`{timezone: UTC, recurrences: [{every: {months: 3}, start: 2027-01-01, end: 2027-01-05, until: 2027-10-01, title: Close}]}`,
			"2027-01-01T00:00:00Z", "2028-06-01T00:00:00Z",
			[]string{"2027-01-01T00:00:00Z/2027-01-06T00:00:00Z Close all day", "2027-04-01T00:00:00Z/2027-04-06T00:00:00Z Close all day", "2027-07-01T00:00:00Z/2027-07-06T00:00:00Z Close all day", "2027-10-01T00:00:00Z/2027-10-06T00:00:00Z Close all day"},
		},
		{
			"every other day, count before except",
			`{timezone: UTC, recurrences: [{every: {days: 2}, start: 2027-01-01, count: 4, except: [2027-01-05]}]}`,
			"2027-01-01T00:00:00Z", "2027-02-01T00:00:00Z",
			[]string{"2027-01-01T00:00:00Z/2027-01-02T00:00:00Z all day", "2027-01-03T00:00:00Z/2027-01-04T00:00:00Z all day", "2027-01-07T00:00:00Z/2027-01-08T00:00:00Z all day"},
		},
		{
			"summer time: the same clock times either side",
			`{timezone: Europe/Stockholm, recurrences: [{every: {weeks: 1}, start: "2027-03-21T01:00", end: "2027-03-21T04:00"}]}`,
			"2027-03-20T00:00:00+01:00", "2027-03-29T00:00:00+02:00",
			[]string{"2027-03-21T01:00:00+01:00/2027-03-21T04:00:00+01:00", "2027-03-28T01:00:00+01:00/2027-03-28T04:00:00+02:00"},
		},
		{
			"the fourth Thursday of November",
			`{timezone: UTC, recurrences: [{every: {years: 1}, months: [november], weekdays: [thursday], nth: [4], start: 2027-01-01}]}`,
			"2027-01-01T00:00:00Z", "2029-01-01T00:00:00Z",
			[]string{"2027-11-25T00:00:00Z/2027-11-26T00:00:00Z all day", "2028-11-23T00:00:00Z/2028-11-24T00:00:00Z all day"},
		},
		{
			"every year with no fields: start's month and day",
			`{timezone: UTC, recurrences: [{every: {years: 1}, start: 2027-03-15}]}`,
			"2027-01-01T00:00:00Z", "2029-01-01T00:00:00Z",
			[]string{"2027-03-15T00:00:00Z/2027-03-16T00:00:00Z all day", "2028-03-15T00:00:00Z/2028-03-16T00:00:00Z all day"},
		},
		{
			"every year in two months: start's day in each",
			`{timezone: UTC, recurrences: [{every: {years: 1}, months: [june, december], start: 2027-01-15}]}`,
			"2027-01-01T00:00:00Z", "2028-01-01T00:00:00Z",
			[]string{"2027-06-15T00:00:00Z/2027-06-16T00:00:00Z all day", "2027-12-15T00:00:00Z/2027-12-16T00:00:00Z all day"},
		},
		{
			"every month from the 31st: months without one are skipped",
			`{timezone: UTC, recurrences: [{every: {months: 1}, start: 2027-01-31}]}`,
			"2027-01-01T00:00:00Z", "2027-04-01T00:00:00Z",
			[]string{"2027-01-31T00:00:00Z/2027-02-01T00:00:00Z all day", "2027-03-31T00:00:00Z/2027-04-01T00:00:00Z all day"},
		},
		{
			"every month on the last day",
			`{timezone: UTC, recurrences: [{every: {months: 1}, daysOfMonth: [-1], start: 2028-01-01}]}`,
			"2028-01-01T00:00:00Z", "2028-03-01T00:00:00Z",
			[]string{"2028-01-31T00:00:00Z/2028-02-01T00:00:00Z all day", "2028-02-29T00:00:00Z/2028-03-01T00:00:00Z all day"},
		},
		{
			"every weekday, a half hour",
			`{timezone: UTC, recurrences: [{every: {days: 1}, weekdays: ["monday:friday"], start: "2027-01-01T09:00", end: "2027-01-01T09:30"}]}`,
			"2027-01-01T00:00:00Z", "2027-01-05T00:00:00Z",
			[]string{"2027-01-01T09:00:00Z/2027-01-01T09:30:00Z", "2027-01-04T09:00:00Z/2027-01-04T09:30:00Z"},
		},
		{
			"an occurrence that starts before the range is cut to it",
			`{timezone: UTC, recurrences: [{every: {days: 1}, start: "2027-01-01T22:00", end: "2027-01-02T02:00"}]}`,
			"2027-01-02T00:00:00Z", "2027-01-02T03:00:00Z",
			[]string{"2027-01-02T00:00:00Z/2027-01-02T02:00:00Z"},
		},
		{
			"nothing before start",
			`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-06-01}]}`,
			"2027-01-01T00:00:00Z", "2027-06-01T00:00:00Z", nil,
		},
		{
			"a start with an offset is read in the zone",
			`{timezone: Asia/Tokyo, recurrences: [{every: {days: 3}, start: "2027-01-01T00:00Z", end: "2027-01-01T01:00Z"}]}`,
			"2027-01-01T00:00:00+09:00", "2027-01-05T00:00:00+09:00",
			[]string{"2027-01-01T09:00:00+09:00/2027-01-01T10:00:00+09:00", "2027-01-04T09:00:00+09:00/2027-01-04T10:00:00+09:00"},
		},
	} {
		got := spansOf(t, parse(t, c.spec), c.from, c.to)
		if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// TestRecurrencesActive checks Active at the edges of occurrences, years
// from start too.
func TestRecurrencesActive(t *testing.T) {
	s := parse(t, `{timezone: Asia/Tokyo, recurrences: [{every: {weeks: 2}, weekdays: [friday], start: "2027-01-08T15:00", end: "2027-01-09T00:00", except: [2035-01-12]}]}`)
	for v, want := range map[string]bool{
		"2027-01-08T14:59:59+09:00": false,
		"2027-01-08T15:00:00+09:00": true,
		"2027-01-08T23:59:59+09:00": true,
		"2027-01-09T00:00:00+09:00": false,
		"2027-01-15T16:00:00+09:00": false, // the week between
		"2027-01-22T16:00:00+09:00": true,
		"2034-12-29T16:00:00+09:00": true, // 2027-01-08 plus 52 fortnights and more
		"2035-01-12T16:00:00+09:00": false,
		"2035-01-26T16:00:00+09:00": true,
	} {
		if got := s.Active(at(t, v)); got != want {
			t.Errorf("%s: active %v, want %v", v, got, want)
		}
	}
	// Summer time ends in the night: 00:00 to 04:00 is five hours, its last
	// one too.
	s = parse(t, `{timezone: Europe/Stockholm, recurrences: [{every: {weeks: 1}, start: "2027-10-24T00:00", end: "2027-10-24T04:00"}]}`)
	for v, want := range map[string]bool{"2027-10-31T03:30:00+01:00": true, "2027-10-31T04:00:00+01:00": false} {
		if got := s.Active(at(t, v)); got != want {
			t.Errorf("summer time, %s: active %v, want %v", v, got, want)
		}
	}
	// Longer than the time between: two occurrences cover one time.
	s = parse(t, `{timezone: UTC, recurrences: [{every: {days: 1}, start: "2027-01-01T12:00", end: "2027-01-03T00:00", count: 2}]}`)
	for v, want := range map[string]bool{
		"2027-01-01T11:00:00Z": false, "2027-01-02T13:00:00Z": true, "2027-01-03T12:00:00Z": true, "2027-01-04T00:00:00Z": false,
	} {
		if got := s.Active(at(t, v)); got != want {
			t.Errorf("long, %s: active %v, want %v", v, got, want)
		}
	}
}

// TestRecurrencesFast checks that a recurrence far from start is as quick
// to ask as one near it.
func TestRecurrencesFast(t *testing.T) {
	s := parse(t, `{timezone: UTC, recurrences: [{every: {days: 1}, start: "2027-01-01T09:00", end: "2027-01-01T10:00"}]}`)
	v := at(t, "2390-06-01T09:30:00Z")
	begin := time.Now()
	for range 1000 {
		s.Active(v)
	}
	if took := time.Since(begin); took > 100*time.Millisecond || !s.Active(v) {
		t.Errorf("Active 363 years on: %v for 1000, %v", took, s.Active(v))
	}
}

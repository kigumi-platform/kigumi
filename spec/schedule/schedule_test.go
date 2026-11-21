package schedule_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
	"kigumi.sadman.xyz/kigumi/spec/schedule"
)

var kinds = func() *catalog.KindSet {
	s, err := catalog.NewKindSet()
	if err != nil {
		panic(err)
	}
	return s
}()

// specOf reads a spec written in YAML as catalog.v1 answers it, JSON.
func specOf(t *testing.T, src string) map[string]any {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(src), &n); err != nil {
		t.Fatal(err)
	}
	e, probs := kinds.Decode(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "apiVersion"}, {Kind: yaml.ScalarNode, Value: "kigumi/v1"},
		{Kind: yaml.ScalarNode, Value: "kind"}, {Kind: yaml.ScalarNode, Value: "Group"},
		{Kind: yaml.ScalarNode, Value: "metadata"}, {Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "name"}, {Kind: yaml.ScalarNode, Value: "x"}}},
		{Kind: yaml.ScalarNode, Value: "spec"}, n.Content[0],
	}})
	if e == nil {
		t.Fatalf("%s: %v", src, probs)
	}
	return e.Spec
}

func parse(t *testing.T, src string) *schedule.Schedule {
	t.Helper()
	s, err := schedule.Parse(specOf(t, src))
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return s
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestActive checks when schedules are active, in their time zones.
func TestActive(t *testing.T) {
	for _, c := range []struct {
		spec   string
		active []string
		not    []string
	}{
		{ // business hours in Tokyo
			`{timezone: Asia/Tokyo, intervals: [{weekdays: ["monday:friday"], times: [{start: "09:00", end: "18:00"}]}]}`,
			[]string{"2027-01-04T09:00:00+09:00", "2027-01-04T00:00:00Z", "2027-01-08T17:59:00+09:00"},
			[]string{"2027-01-04T08:59:00+09:00", "2027-01-04T18:00:00+09:00", "2027-01-09T12:00:00+09:00", "2027-01-04T12:00:00Z"},
		},
		{ // an interval of fields left out is always
			`{timezone: UTC, intervals: [{}]}`, []string{"2027-06-01T00:00:00Z"}, nil,
		},
		{ // no intervals and no periods is never
			`{timezone: UTC}`, nil, []string{"2027-06-01T00:00:00Z"},
		},
		{ // the last three days of each month, February in a leap year
			`{timezone: UTC, intervals: [{daysOfMonth: ["-3:-1"]}]}`,
			[]string{"2028-02-27T00:00:00Z", "2028-02-29T23:59:00Z", "2027-04-28T00:00:00Z"},
			[]string{"2028-02-26T23:59:00Z", "2027-04-27T12:00:00Z", "2027-05-01T00:00:00Z"},
		},
		{ // 31 is no day of April; -31 counts back past its first
			`{timezone: UTC, intervals: [{daysOfMonth: ["31"]}, {months: [february], daysOfMonth: ["-31:1"]}]}`,
			[]string{"2027-01-31T00:00:00Z", "2027-02-01T00:00:00Z"},
			[]string{"2027-04-30T00:00:00Z", "2027-02-02T00:00:00Z"},
		},
		{ // numbers as numbers, months by name and number, years
			`{timezone: UTC, intervals: [{daysOfMonth: [1, "15"], months: [december, "1:2"], years: [2027]}]}`,
			[]string{"2027-12-01T00:00:00Z", "2027-01-15T10:00:00Z", "2027-02-01T00:00:00Z"},
			[]string{"2027-03-01T00:00:00Z", "2028-12-01T00:00:00Z", "2027-12-02T00:00:00Z"},
		},
		{ // to midnight
			`{timezone: Europe/Stockholm, intervals: [{times: [{start: "22:00", end: "24:00"}, {start: "00:00", end: "06:00"}]}]}`,
			[]string{"2027-01-04T23:59:00+01:00", "2027-01-04T21:00:00Z", "2027-01-05T05:59:00+01:00"},
			[]string{"2027-01-04T21:59:00+01:00", "2027-01-05T06:00:00+01:00"},
		},
		{ // summer time: 09:00 local is 07:00 UTC in July and 08:00 in January
			`{timezone: Europe/Stockholm, intervals: [{times: [{start: "09:00", end: "10:00"}]}]}`,
			[]string{"2027-07-01T07:00:00Z", "2027-01-01T08:00:00Z"},
			[]string{"2027-07-01T08:00:00Z", "2027-01-01T07:00:00Z"},
		},
		{ // a date is its whole day in the zone; a date as end is included
			`{timezone: Asia/Tokyo, periods: [{start: 2027-01-01, title: "New Year's Day"}, {start: 2027-05-03, end: 2027-05-05}]}`,
			[]string{"2027-01-01T00:00:00+09:00", "2026-12-31T15:00:00Z", "2027-01-01T23:59:59+09:00", "2027-05-05T23:00:00+09:00"},
			[]string{"2026-12-31T23:59:59+09:00", "2027-01-02T00:00:00+09:00", "2027-05-06T00:00:00+09:00", "2027-05-02T23:59:00+09:00"},
		},
		{ // a time as end is not included; an offset is its own
			`{timezone: Asia/Tokyo, periods: [{start: "2027-02-03T22:00", end: "2027-02-04T02:00"}, {start: "2027-03-01T00:00:00Z", end: "2027-03-01T01:00Z"}]}`,
			[]string{"2027-02-03T22:00:00+09:00", "2027-02-04T01:59:00+09:00", "2027-03-01T00:30:00Z"},
			[]string{"2027-02-04T02:00:00+09:00", "2027-02-03T21:59:00+09:00", "2027-03-01T00:30:00+09:00"},
		},
	} {
		s := parse(t, c.spec)
		for _, v := range c.active {
			if !s.Active(at(t, v)) {
				t.Errorf("%s: not active at %s", c.spec, v)
			}
		}
		for _, v := range c.not {
			if s.Active(at(t, v)) {
				t.Errorf("%s: active at %s", c.spec, v)
			}
		}
	}
	if s := parse(t, `{timezone: Asia/Tokyo}`); s.Location().String() != "Asia/Tokyo" {
		t.Errorf("location %s", s.Location())
	}
}

// spansOf answers s's spans in [from, to) as "start/end", with the title
// and "all day" after, in the schedule's zone.
func spansOf(t *testing.T, s *schedule.Schedule, from, to string) []string {
	t.Helper()
	var out []string
	for _, sp := range s.Spans(at(t, from), at(t, to)) {
		v := sp.Start.Format(time.RFC3339) + "/" + sp.End.Format(time.RFC3339)
		if sp.Title != "" {
			v += " " + sp.Title
		}
		if sp.AllDay {
			v += " all day"
		}
		out = append(out, v)
	}
	return out
}

func TestSpans(t *testing.T) {
	for _, c := range []struct {
		spec, from, to string
		want           []string
	}{
		{ // business hours, cut to the range
			`{timezone: Asia/Tokyo, intervals: [{weekdays: ["monday:friday"], times: [{start: "09:00", end: "12:00"}, {start: "11:00", end: "18:00"}]}]}`,
			"2027-01-08T10:00:00+09:00", "2027-01-11T12:00:00+09:00",
			[]string{"2027-01-08T10:00:00+09:00/2027-01-08T18:00:00+09:00", "2027-01-11T09:00:00+09:00/2027-01-11T12:00:00+09:00"},
		},
		{ // whole days in a row are one span; to midnight joins the next day
			`{timezone: UTC, intervals: [{weekdays: [saturday, sunday]}, {weekdays: [friday], times: [{start: "20:00", end: "24:00"}]}]}`,
			"2027-01-04T00:00:00Z", "2027-01-11T00:00:00Z",
			[]string{"2027-01-08T20:00:00Z/2027-01-11T00:00:00Z"},
		},
		{ // from midnight is not all day; a span before the range is none
			`{timezone: UTC, intervals: [{times: [{start: "00:00", end: "06:00"}]}]}`,
			"2027-01-04T07:00:00Z", "2027-01-05T12:00:00Z",
			[]string{"2027-01-05T00:00:00Z/2027-01-05T06:00:00Z"},
		},
		{ // ... and all day when every part is
			`{timezone: UTC, intervals: [{weekdays: [saturday, sunday]}]}`,
			"2027-01-04T00:00:00Z", "2027-01-11T00:00:00Z",
			[]string{"2027-01-09T00:00:00Z/2027-01-11T00:00:00Z all day"},
		},
		{ // the last day of February, a leap year
			`{timezone: UTC, intervals: [{daysOfMonth: ["-1"]}]}`,
			"2028-02-01T00:00:00Z", "2028-03-15T00:00:00Z",
			[]string{"2028-02-29T00:00:00Z/2028-03-01T00:00:00Z all day"},
		},
		{ // summer time starts: 01:00 to 04:00 local is two hours
			`{timezone: Europe/Stockholm, intervals: [{times: [{start: "01:00", end: "04:00"}]}]}`,
			"2027-03-28T00:00:00+01:00", "2027-03-29T00:00:00+02:00",
			[]string{"2027-03-28T01:00:00+01:00/2027-03-28T04:00:00+02:00"},
		},
		{ // periods keep their titles; dates are all day; a range overlapping is cut
			`{timezone: Asia/Tokyo, periods: [{start: 2027-05-03, end: 2027-05-05, title: Golden Week}, {start: 2027-01-01, title: "New Year's Day"}, {start: "2027-05-04T10:00", end: 2027-05-04}, {start: 2027-05-10, end: "2027-05-10T12:00"}, {start: 2027-06-01}]}`,
			"2027-01-01T12:00:00+09:00", "2027-05-31T00:00:00+09:00",
			[]string{
				"2027-01-01T12:00:00+09:00/2027-01-02T00:00:00+09:00 New Year's Day all day",
				"2027-05-03T00:00:00+09:00/2027-05-06T00:00:00+09:00 Golden Week all day",
				"2027-05-04T10:00:00+09:00/2027-05-05T00:00:00+09:00",
				"2027-05-10T00:00:00+09:00/2027-05-10T12:00:00+09:00",
			},
		},
		{ // never
			`{timezone: UTC}`, "2027-01-01T00:00:00Z", "2028-01-01T00:00:00Z", nil,
		},
	} {
		got := spansOf(t, parse(t, c.spec), c.from, c.to)
		if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s:\n got %q\nwant %q", c.spec, got, c.want)
		}
	}
	// A range longer than MaxSpanRange is cut to it.
	s := parse(t, `{timezone: UTC, intervals: [{}]}`)
	from := at(t, "2027-01-01T00:00:00Z")
	if got := s.Spans(from, from.Add(10*schedule.MaxSpanRange)); len(got) != 1 || !got[0].End.Equal(from.Add(schedule.MaxSpanRange)) {
		t.Errorf("long range: %v", got)
	}
}

func TestDaySpans(t *testing.T) {
	s := parse(t, `{timezone: Asia/Tokyo, intervals: [{times: [{start: "09:00", end: "12:00"}, {start: "22:00", end: "23:00"}]}], periods: [{start: 2027-05-03, end: 2027-05-05, title: Golden Week}]}`)
	var got []string
	// From 10:00 UTC on May 2 (19:00 in Tokyo) to 01:00 UTC on May 3
	// (10:00): the whole days touched are May 2 and May 3 in Tokyo.
	for _, sp := range s.DaySpans(at(t, "2027-05-02T10:00:00Z"), at(t, "2027-05-03T01:00:00Z")) {
		v := sp.Start.Format(time.RFC3339) + "/" + sp.End.Format(time.RFC3339)
		if sp.AllDay {
			v += " all day"
		}
		got = append(got, v)
	}
	want := []string{
		"2027-05-02T22:00:00+09:00/2027-05-02T23:00:00+09:00",         // in the range
		"2027-05-03T00:00:00+09:00/2027-05-04T00:00:00+09:00 all day", // cut to whole days
		"2027-05-03T09:00:00+09:00/2027-05-03T12:00:00+09:00",         // overlaps the end, kept whole
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q\nwant %q", got, want)
	}
	// A time ending exactly at from, or starting exactly at to, is out.
	if got := s.DaySpans(at(t, "2027-05-10T03:00:00Z"), at(t, "2027-05-10T13:00:00Z")); len(got) != 0 {
		t.Errorf("edges: %v", got)
	}
}

// TestSpansAgreeWithActive checks, every quarter hour of each schedule
// TestActive reads, that Spans covers exactly when Active is true.
func TestSpansAgreeWithActive(t *testing.T) {
	for _, spec := range []string{
		`{timezone: Asia/Tokyo, intervals: [{weekdays: ["monday:friday"], times: [{start: "09:00", end: "18:00"}]}]}`,
		`{timezone: UTC, intervals: [{daysOfMonth: ["-3:-1"]}, {daysOfMonth: ["31"]}, {months: [february], daysOfMonth: ["-31:1"]}]}`,
		`{timezone: UTC, intervals: [{daysOfMonth: [1, "15"], months: [december, "1:2"], years: [2027]}]}`,
		`{timezone: Europe/Stockholm, intervals: [{weekdays: [sunday], times: [{start: "22:00", end: "24:00"}, {start: "00:00", end: "06:00"}]}, {times: [{start: "01:00", end: "03:30"}]}]}`,
		`{timezone: Asia/Tokyo, periods: [{start: 2027-01-01}, {start: 2027-05-03, end: 2027-05-05}, {start: "2027-02-03T22:00", end: "2027-02-04T02:00"}]}`,
		`{timezone: Europe/Stockholm, recurrences: [{every: {weeks: 2}, weekdays: [friday, sunday], start: "2027-01-01T22:00", end: "2027-01-02T03:00", except: [2027-01-15]}, {every: {months: 1}, weekdays: [saturday], nth: [-1, 1], start: 2026-12-01, end: 2026-12-02}]}`,
		`{timezone: UTC, recurrences: [{every: {days: 3}, start: "2026-12-20T12:00", end: "2026-12-24T00:00", count: 30}]}`,
	} {
		s := parse(t, spec)
		from, to := at(t, "2026-12-25T00:00:00Z"), at(t, "2027-05-10T00:00:00Z")
		if testing.Short() {
			to = at(t, "2027-01-10T00:00:00Z")
		}
		spans := s.Spans(from, to)
		for i := 1; i < len(spans); i++ {
			if spans[i].Start.Before(spans[i-1].Start) {
				t.Errorf("%s: not in order at %v", spec, spans[i])
			}
		}
		for v := from; v.Before(to); v = v.Add(15 * time.Minute) {
			in := false
			for _, sp := range spans {
				in = in || (!v.Before(sp.Start) && v.Before(sp.End))
			}
			if in != s.Active(v) {
				t.Errorf("%s at %s: in a span %v, active %v", spec, v, in, s.Active(v))
				break
			}
		}
	}
}

// TestProblems checks that a spec that cannot be used as written says
// where and why, and is not used at all.
func TestProblems(t *testing.T) {
	for spec, want := range map[string]string{
		`{}`:                       "timezone: is missing",
		`{timezone: Local}`:        "timezone: Local depends on the host",
		`{timezone: Mars/Olympus}`: `timezone: "Mars/Olympus" is not an IANA time zone`,
		`{timezone: UTC, intervals: [{weekday: [monday]}]}`:                                                                 "intervals[0].weekday: is not a field; want times, weekdays, daysOfMonth, months, years",
		`{timezone: UTC, intervals: [{times: [{start: "09:00", stop: "10:00"}]}]}`:                                          "intervals[0].times[0].stop: is not a field",
		`{timezone: UTC, periods: [{start: 2027-01-01, name: x}]}`:                                                          "periods[0].name: is not a field",
		`{timezone: UTC, intervals: [{weekdays: [funday]}]}`:                                                                `intervals[0].weekdays[0]: "funday" is not a weekday`,
		`{timezone: UTC, intervals: [{weekdays: ["saturday:sunday"]}]}`:                                                     `intervals[0].weekdays[0]: "saturday:sunday" ends before it starts; weeks run sunday to saturday`,
		`{timezone: UTC, intervals: [{weekdays: [Monday]}]}`:                                                                `"Monday" is not a weekday`,
		`{timezone: UTC, intervals: [{daysOfMonth: [0]}]}`:                                                                  `intervals[0].daysOfMonth[0]: "0" is not a day of the month`,
		`{timezone: UTC, intervals: [{daysOfMonth: ["32"]}]}`:                                                               `"32" is not a day of the month`,
		`{timezone: UTC, intervals: [{daysOfMonth: ["5:1"]}]}`:                                                              `intervals[0].daysOfMonth[0]: "5:1" ends before it starts`,
		`{timezone: UTC, intervals: [{daysOfMonth: ["-1:-3"]}]}`:                                                            `"-1:-3" ends before it starts`,
		`{timezone: UTC, intervals: [{months: ["13"]}]}`:                                                                    `intervals[0].months[0]: "13" is not a month`,
		`{timezone: UTC, intervals: [{months: ["november:february"]}]}`:                                                     `"november:february" ends before it starts; write two ranges`,
		`{timezone: UTC, intervals: [{years: ["27"]}]}`:                                                                     `intervals[0].years[0]: "27" is not a year`,
		`{timezone: UTC, intervals: [{years: ["2030:2027"]}]}`:                                                              `"2030:2027" ends before it starts`,
		`{timezone: UTC, intervals: [{times: [{start: "9:00", end: "18:00"}]}]}`:                                            `intervals[0].times[0].start: "9:00" is not a time of day`,
		`{timezone: UTC, intervals: [{times: [{start: "09:00", end: "24:01"}]}]}`:                                           `intervals[0].times[0].end: "24:01" is not a time of day`,
		`{timezone: UTC, intervals: [{times: [{start: "24:00", end: "24:00"}]}]}`:                                           "intervals[0].times[0].start: 24:00 is the end of a day",
		`{timezone: UTC, intervals: [{times: [{start: "22:00", end: "06:00"}]}]}`:                                           "intervals[0].times[0]: 22:00-06:00 ends before it starts; a range never crosses midnight, so write two, 22:00-24:00 and 00:00-06:00",
		`{timezone: UTC, intervals: [{times: [{start: "10:00", end: "10:00"}]}]}`:                                           "ends before it starts",
		`{timezone: UTC, periods: [{start: 2027-13-01}]}`:                                                                   `periods[0].start: "2027-13-01" is not a date`,
		`{timezone: UTC, periods: [{start: "2027-01-01T10:00"}]}`:                                                           "periods[0].end: is missing: a period that starts at a time needs one",
		`{timezone: UTC, periods: [{start: 2027-01-01, end: tomorrow}]}`:                                                    `periods[0].end: "tomorrow" is not a date`,
		`{timezone: UTC, periods: [{start: 2027-01-02, end: 2027-01-01}]}`:                                                  "periods[0]: ends at 2027-01-01, before it starts",
		`{timezone: UTC, periods: [{start: "2027-01-01T10:00", end: "2027-01-01T10:00"}]}`:                                  "before it starts",
		`{timezone: UTC, intervals: [{weekdays: monday}]}`:                                                                  "weekdays: want []string",
		`{timezone: UTC, recurrences: [{start: 2027-01-01}]}`:                                                               "recurrences[0].every: is missing",
		`{timezone: UTC, recurrences: [{every: {weeks: 2, days: 1}, start: 2027-01-01}]}`:                                   "recurrences[0].every: name one of days, weeks, months or years",
		`{timezone: UTC, recurrences: [{every: {}, start: 2027-01-01}]}`:                                                    "recurrences[0].every: name one of",
		`{timezone: UTC, recurrences: [{every: {weeks: 1001}, start: 2027-01-01}]}`:                                         "recurrences[0].every.weeks: 1001 is not 1 to 1000",
		`{timezone: UTC, recurrences: [{every: {days: -1}, start: 2027-01-01}]}`:                                            "recurrences[0].every.days: -1 is not 1 to 1000",
		`{timezone: UTC, recurrences: [{every: {fortnights: 1}, start: 2027-01-01}]}`:                                       "recurrences[0].every.fortnights: is not a field; want days, weeks, months, years",
		`{timezone: UTC, recurrences: [{every: {weeks: 1}, start: 2027-01-01, on: x}]}`:                                     "recurrences[0].on: is not a field",
		`{timezone: UTC, recurrences: [{every: {months: 1}, weekdays: [friday], nth: [0], start: 2027-01-01}]}`:             "recurrences[0].nth[0]: 0 is not 1 to 5, or -1 to -5",
		`{timezone: UTC, recurrences: [{every: {months: 1}, weekdays: [friday], nth: [6], start: 2027-01-01}]}`:             "recurrences[0].nth[0]: 6 is not",
		`{timezone: UTC, recurrences: [{every: {months: 1}, nth: [1], start: 2027-01-01}]}`:                                 "recurrences[0].nth: counts a weekday in its month: name the weekdays",
		`{timezone: UTC, recurrences: [{every: {weeks: 1}, weekdays: [friday], nth: [1], start: 2027-01-01}]}`:              "recurrences[0].nth: counts a weekday in its month: use it with every months or years",
		`{timezone: UTC, recurrences: [{every: {weeks: 1}, weekdays: [funday], start: 2027-01-01}]}`:                        `recurrences[0].weekdays[0]: "funday" is not a weekday`,
		`{timezone: UTC, recurrences: [{every: {weeks: 1}, weekdays: ["saturday:sunday"], start: 2027-01-01}]}`:             `recurrences[0].weekdays[0]: "saturday:sunday" ends before it starts`,
		`{timezone: UTC, recurrences: [{every: {months: 1}, daysOfMonth: ["32"], start: 2027-01-01}]}`:                      `recurrences[0].daysOfMonth[0]: "32" is not a day of the month`,
		`{timezone: UTC, recurrences: [{every: {months: 1}, daysOfMonth: ["5:1"], start: 2027-01-01}]}`:                     `recurrences[0].daysOfMonth[0]: "5:1" ends before it starts`,
		`{timezone: UTC, recurrences: [{every: {years: 1}, months: ["13"], start: 2027-01-01}]}`:                            `recurrences[0].months[0]: "13" is not a month`,
		`{timezone: UTC, recurrences: [{every: {years: 1}, months: ["3:1"], start: 2027-01-01}]}`:                           `recurrences[0].months[0]: "3:1" ends before it starts`,
		`{timezone: UTC, recurrences: [{every: {days: 1}}]}`:                                                                "recurrences[0].start: is missing",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: soon}]}`:                                                   `recurrences[0].start: "soon" is not a date`,
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: "2027-01-01T10:00"}]}`:                                     "recurrences[0].end: is missing: a recurrence that starts at a time needs one",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, end: later}]}`:                                 `recurrences[0].end: "later" is not a date`,
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: "2027-01-01T10:00", end: "2027-01-01T10:00"}]}`:            "recurrences[0]: ends at 2027-01-01T10:00, before it starts",
		`{timezone: UTC, recurrences: [{every: {years: 1}, start: 2027-01-01, end: 2028-01-02}]}`:                           "recurrences[0]: is longer than 366 days each time",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, until: 2027-02-01, count: 3}]}`:                "recurrences[0]: until and count together",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, until: 2026-12-31}]}`:                          "recurrences[0].until: is before start",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, until: someday}]}`:                             `recurrences[0].until: "someday" is not a date`,
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, count: -1}]}`:                                  "recurrences[0].count: -1 is not 1 to 10000",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, count: 0}]}`:                                   "recurrences[0].count: 0 is not 1 to 10000",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, except: [2027-02-30]}]}`:                       `recurrences[0].except[0]: "2027-02-30" is not a date`,
		`{timezone: UTC, recurrences: [{every: {months: 1}, months: [april], daysOfMonth: [31], start: 2027-01-01}]}`:       "recurrences[0]: never happens: no day from start matches all it names",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, count: 2, except: [2027-01-01, 2027-01-02]}]}`: "recurrences[0].except: takes out every occurrence",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, until: 2027-01-01, except: [2027-01-01]}]}`:    "recurrences[0].except: takes out every occurrence",
		`{timezone: UTC, recurrences: [{every: {weeks: 2}, weekdays: [friday], start: 2027-01-08, except: [2027-01-15]}]}`:  "recurrences[0].except[0]: 2027-01-15 is not a day it is on, so it takes nothing out",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-08, except: [2027-01-07]}]}`:                       "recurrences[0].except[0]: 2027-01-07 is not a day it is on",
		`{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, count: 3, except: [2027-01-04]}]}`:             "recurrences[0].except[0]: 2027-01-04 is not a day it is on",
	} {
		s, err := schedule.Parse(specOf(t, spec))
		var ps schedule.Problems
		if !errors.As(err, &ps) || s != nil {
			t.Errorf("%s: got %v, %v", spec, s, err)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q in %q", spec, want, err)
		}
	}
	// Every problem, not the first.
	_, err := schedule.Parse(specOf(t, `{timezone: UTC, intervals: [{weekdays: [funday], months: ["13"]}]}`))
	if ps, _ := err.(schedule.Problems); len(ps) != 2 || ps[0].Field != "intervals[0].weekdays[0]" || ps[1].Field != "intervals[0].months[0]" {
		t.Errorf("problems %#v", err)
	}
}

// TestSchemaAgrees checks that the schema never refuses a spec the engine
// uses, and refuses what the engine does where a schema can say so: the
// engine's other rules are the ones listed as engine only.
func TestSchemaAgrees(t *testing.T) {
	schema, err := kinds.Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		spec       string
		engineOnly bool // a rule a schema cannot say: refused by the engine only
	}{
		{spec: `{timezone: Asia/Tokyo, intervals: [{weekdays: ["monday:friday", saturday], times: [{start: "00:00", end: "24:00"}], daysOfMonth: [1, "-3:-1", "1:-1"], months: [january, "2:12"], years: [2027, "2027:2030"]}], periods: [{start: 2027-01-01, end: "2027-01-02T10:00:00+09:00", title: x}, {start: "2027-01-01T10:00Z", end: "2027-01-01T20:00:30"}]}`},
		{spec: `{timezone: Mars/Olympus}`, engineOnly: true},
		{spec: `{timezone: Local}`, engineOnly: true},
		{spec: `{timezone: UTC, intervals: [{daysOfMonth: ["32"]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, intervals: [{daysOfMonth: [0]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, intervals: [{weekdays: ["saturday:sunday"]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, intervals: [{months: ["3:1"]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, intervals: [{years: ["2030:2027"]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, intervals: [{times: [{start: "22:00", end: "06:00"}]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, intervals: [{times: [{start: "24:00", end: "24:00"}]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, periods: [{start: 2027-02-30}]}`, engineOnly: true},
		{spec: `{timezone: UTC, periods: [{start: "2027-01-01T10:00"}]}`, engineOnly: true},
		{spec: `{timezone: UTC, periods: [{start: 2027-01-02, end: 2027-01-01}]}`, engineOnly: true},
		{spec: `{}`},
		{spec: `{timezone: ""}`},
		{spec: `{timezone: UTC, intervals: [{weekday: [monday]}]}`},
		{spec: `{timezone: UTC, intervals: [{times: [{start: "09:00"}]}]}`},
		{spec: `{timezone: UTC, intervals: [{weekdays: [Monday]}]}`},
		{spec: `{timezone: UTC, intervals: [{weekdays: ["monday:"]}]}`},
		{spec: `{timezone: UTC, intervals: [{daysOfMonth: ["1:5:7"]}]}`},
		{spec: `{timezone: UTC, intervals: [{months: ["13"]}]}`},
		{spec: `{timezone: UTC, intervals: [{months: [jan]}]}`},
		{spec: `{timezone: UTC, intervals: [{years: ["27"]}]}`},
		{spec: `{timezone: UTC, intervals: [{times: [{start: "9:00", end: "10:00"}]}]}`},
		{spec: `{timezone: UTC, intervals: [{times: [{start: "09:00", end: "24:30"}]}]}`},
		{spec: `{timezone: UTC, periods: [{start: tomorrow}]}`},
		{spec: `{timezone: UTC, periods: [{start: "2027-01-01 10:00", end: "2027-01-01 11:00"}]}`},
		{spec: `{timezone: UTC, periods: [{end: 2027-01-01}]}`},
		{spec: `{timezone: UTC, periods: [{start: 2027-01-01, name: x}]}`},
		{spec: `{timezone: UTC, type: on-call}`},
		{spec: `{timezone: UTC, type: Holidays}`},
		{spec: `{timezone: UTC, type: "-x"}`},
		{spec: `{timezone: UTC, type: ""}`},
		{spec: `{timezone: UTC, type: ` + strings.Repeat("x", 64) + `}`},
		{spec: `{timezone: UTC, recurrences: [{every: {weeks: 2}, weekdays: [friday, "monday:tuesday"], daysOfMonth: [1, "-3:-1"], months: [january, "2:12"], start: "2027-01-08T15:00", end: "2027-01-09T00:00", until: 2030-01-01, except: [2027-02-01], title: x}, {every: {months: 1}, weekdays: [saturday], nth: [-1, 2], start: 2027-01-01, end: 2027-01-02, count: 12}, {every: {days: 1000}, start: "2027-01-01T00:00Z", end: "2027-01-01T01:00:30"}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {weeks: 1}, weekdays: [friday], nth: [1], start: 2027-01-01}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {months: 1}, nth: [1], start: 2027-01-01}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {weeks: 1}, weekdays: ["saturday:sunday"], start: 2027-01-01}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: "2027-01-01T10:00"}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-02, end: 2027-01-01}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {years: 1}, start: 2027-01-01, end: 2028-01-02}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, until: 2027-02-01, count: 3}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, until: 2026-12-31}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {weeks: 2}, start: 2027-01-08, except: [2027-01-15]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, except: [2027-02-30]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {months: 1}, months: [april], daysOfMonth: [31], start: 2027-01-01}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, count: 1, except: [2027-01-01]}]}`, engineOnly: true},
		{spec: `{timezone: UTC, recurrences: [{start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {}, start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {weeks: 1, days: 1}, start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {weeks: 0}, start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {weeks: 1001}, start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {fortnights: 1}, start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {months: 1}, weekdays: [friday], nth: [0], start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {months: 1}, weekdays: [friday], nth: [-6], start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {months: 1}, weekdays: [Friday], start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {months: 1}, daysOfMonth: ["1:2:3"], start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {years: 1}, months: [jan], start: 2027-01-01}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: soon}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, count: 0}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, count: 10001}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, except: ["2027-01-01T10:00"]}]}`},
		{spec: `{timezone: UTC, recurrences: [{every: {days: 1}, start: 2027-01-01, on: x}]}`},
	} {
		_, engineErr := schedule.Parse(specOf(t, c.spec))
		var doc any
		rest := strings.TrimPrefix(c.spec, "{")
		if rest != "}" {
			rest = ", " + rest
		}
		src := `{apiVersion: kigumi/v1, kind: Schedule, metadata: {name: s}, spec: {owner: dev` + rest + "}"
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(src), &n); err != nil {
			t.Fatal(err)
		}
		kinds.Decode(n.Content[0]) // as a catalog reads it: dates as written
		if err := n.Content[0].Decode(&doc); err != nil {
			t.Fatal(err)
		}
		schemaProbs := schema.Validate(doc)
		switch {
		case engineErr == nil && len(schemaProbs) > 0:
			t.Errorf("%s: the engine uses it, the schema refuses it: %v", c.spec, schemaProbs)
		case engineErr == nil:
		case c.engineOnly && len(schemaProbs) > 0:
			t.Errorf("%s: listed as engine only, but the schema refuses it too: %v", c.spec, schemaProbs)
		case !c.engineOnly && len(schemaProbs) == 0:
			t.Errorf("%s: the engine refuses it (%v), the schema does not; make the schema say so or list it as engine only", c.spec, engineErr)
		}
		if c.engineOnly && engineErr == nil {
			t.Errorf("%s: listed as engine only, but the engine uses it", c.spec)
		}
	}
}

// TestSchemaExamples checks that the schema's examples are schedules.
func TestSchemaExamples(t *testing.T) {
	b, err := catalog.FS.ReadFile("kinds/schedule.yml")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties map[string]struct {
			Examples []any `yaml:"examples"`
		} `yaml:"properties"`
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, field := range []string{"timezone", "type", "intervals", "periods", "recurrences"} {
		for _, ex := range s.Properties[field].Examples {
			spec := map[string]any{"timezone": "UTC", field: ex}
			got, err := schedule.Parse(spec)
			switch {
			case err != nil:
				t.Errorf("%s example %v: %v", field, ex, err)
			case field == "type" && got.Type() != ex:
				t.Errorf("type example %v: Type %q", ex, got.Type())
			}
			n++
		}
	}
	if n < 5 {
		t.Errorf("only %d examples", n)
	}
}

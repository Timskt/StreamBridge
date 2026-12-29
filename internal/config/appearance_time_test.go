package config

import (
	"testing"
	"time"
)

func appearanceTestTime(t testing.TB, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func appearanceTestPlan(t testing.TB, rule AppearanceRule) *AppearancePlan {
	t.Helper()
	plan, err := CompileAppearance(rule)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestAppearanceNextPointUsesStrictNanosecondAnchor(t *testing.T) {
	const anchor = "2026-12-28T09:00:00.123456789+08:00"
	start := appearanceTestTime(t, anchor)
	once := appearanceTestPlan(t, AppearanceRule{ID: "point", Mode: "once", StartAt: anchor, DurationSeconds: 5})
	if !once.Next(start.Add(-time.Nanosecond)).Equal(start) || !once.Next(start).IsZero() {
		t.Fatal("one-shot occurrence did not use the exact anchor")
	}
	interval := appearanceTestPlan(t, AppearanceRule{ID: "repeat", Mode: "interval", StartAt: anchor, IntervalSeconds: 30, DurationSeconds: 5})
	far := time.Date(6501, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		at, want time.Time
	}{
		{start.Add(-time.Nanosecond), start},
		{start, start.Add(30 * time.Second)},
		{start.Add(30*time.Second - time.Nanosecond), start.Add(30 * time.Second)},
		{start.Add(30 * time.Second), start.Add(time.Minute)},
		{far, far.Add(123456789 * time.Nanosecond)},
	} {
		if got := interval.Next(tc.at); !got.Equal(tc.want) {
			t.Errorf("Next(%s) = %s, want %s", tc.at, got, tc.want)
		}
	}
	for _, rule := range []AppearanceRule{
		{ID: "static", Mode: "always"}, {ID: "click", Mode: "manual"},
		{ID: "event", Mode: "event", Event: "alarm", DurationSeconds: 1},
		{ID: "variable", Mode: "variable", Variable: &AppearanceCondition{Key: "business:alarm", Operator: "exists"}},
	} {
		if plan := appearanceTestPlan(t, rule); !plan.Next(start).IsZero() {
			t.Errorf("mode %q has an unexpected clock point", rule.Mode)
		}
	}
}

func TestAppearanceRandomIsBoundedAndReproducible(t *testing.T) {
	rule := AppearanceRule{
		ID: "random1", Mode: "random", StartAt: "2026-01-01T00:00:00.123456789Z",
		MinIntervalSeconds: 7, MaxIntervalSeconds: 53, DurationSeconds: 2,
	}
	plan, restarted := appearanceTestPlan(t, rule), appearanceTestPlan(t, rule)
	at := plan.Start
	var gaps [54]bool
	for range 1000 {
		point := plan.Next(at)
		gap := point.Sub(at)
		if gap < 7*time.Second || gap > 53*time.Second || gap%time.Second != 0 {
			t.Fatalf("random gap outside 7–53 seconds: %s", gap)
		}
		gaps[gap/time.Second] = true
		if got := restarted.Next(point.Add(-time.Nanosecond)); !got.Equal(point) {
			t.Fatalf("random point after restart = %s, want %s", got, point)
		}
		at = point
	}
	for gap := 7; gap <= 53; gap++ {
		if !gaps[gap] {
			t.Errorf("gap %ds never occurred in the fixed sample", gap)
		}
	}
	far := appearanceTestTime(t, "6501-01-01T00:00:01Z")
	if got := plan.Next(far); !got.After(far) || got.Sub(far) > 53*time.Second {
		t.Fatalf("far random point = %s", got)
	}
	rule.MinIntervalSeconds, rule.MaxIntervalSeconds = 30, 30
	fixed := appearanceTestPlan(t, rule)
	if got := fixed.Next(fixed.Start); !got.Equal(fixed.Start.Add(30 * time.Second)) {
		t.Fatalf("equal min/max random point = %s", got)
	}
}

func TestAppearanceCalendarPeriodAndExceptions(t *testing.T) {
	workdays := Schedule{TimeZone: "Asia/Shanghai", Start: "09:00", End: "18:00", Days: []string{"mon", "tue", "wed", "thu", "fri"}}
	overnight := Schedule{
		TimeZone: "Asia/Shanghai", Start: "22:00", End: "02:00", Days: []string{"mon"},
		IncludeDates: []string{"2026-12-22"}, ExcludeDates: []string{"2026-12-28"},
	}
	dates := Schedule{TimeZone: "UTC", Start: "09:00", End: "10:00", IncludeDates: []string{"2026-01-02", "2044-12-31", "2099-12-31"}}
	for _, tc := range []struct {
		name     string
		calendar *Schedule
		mode     string
		anchor   string
		at, want string
	}{
		{"weekday first", &workdays, "interval", "", "2026-12-28T08:59:59+08:00", "2026-12-28T09:00:00+08:00"},
		{"weekday next", &workdays, "interval", "", "2026-12-28T09:00:00+08:00", "2026-12-28T09:30:00+08:00"},
		{"weekday close", &workdays, "interval", "", "2026-12-28T17:30:00+08:00", "2026-12-29T09:00:00+08:00"},
		{"skip weekend", &workdays, "interval", "", "2026-12-25T17:30:00+08:00", "2026-12-28T09:00:00+08:00"},
		{"overnight", &overnight, "interval", "", "2026-12-22T01:00:00+08:00", "2026-12-22T01:30:00+08:00"},
		{"add service day", &overnight, "calendar", "", "2026-12-22T02:00:00+08:00", "2026-12-22T22:00:00+08:00"},
		{"exclude service day", &overnight, "interval", "", "2026-12-23T01:59:59+08:00", "2027-01-04T22:00:00+08:00"},
		{"sparse dates", &dates, "calendar", "", "2026-01-02T10:00:00Z", "2044-12-31T09:00:00Z"},
		{"last date passed", &dates, "calendar", "", "2099-12-31T09:59:00Z", ""},
		{"anchor inside", &dates, "interval", "2044-12-31T09:15:00Z", "2026-01-02T09:00:00Z", "2044-12-31T09:15:00Z"},
		{"anchor at end", &dates, "interval", "2044-12-31T10:00:00Z", "2026-01-02T09:00:00Z", "2099-12-31T09:00:00Z"},
		{"anchor after end", &dates, "interval", "2099-12-31T10:15:00Z", "2044-12-31T09:00:00Z", ""},
		{"random restarts at next opening", &workdays, "random", "", "2026-12-25T17:59:59+08:00", "2026-12-28T09:00:00+08:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := AppearanceRule{ID: "calendar", Mode: tc.mode, Calendar: tc.calendar, StartAt: tc.anchor}
			switch tc.mode {
			case "interval":
				rule.IntervalSeconds, rule.DurationSeconds = 1800, 1
			case "random":
				rule.MinIntervalSeconds, rule.MaxIntervalSeconds, rule.DurationSeconds = 3, 43, 1
			}
			plan := appearanceTestPlan(t, rule)
			at := appearanceTestTime(t, tc.at)
			var want time.Time
			if tc.want != "" {
				want = appearanceTestTime(t, tc.want)
			}
			if got := plan.Next(at); !got.Equal(want) {
				t.Fatalf("Next(%s) = %s, want %s", at, got, want)
			}
		})
	}
}

func TestScheduleWindowAcrossClockTransitions(t *testing.T) {
	for _, tc := range []struct {
		name, zone, wallStart, wallEnd string
		days                           []string
		at, start, end                 string
	}{
		{"spring clips nonexistent start", "America/New_York", "02:30", "03:30", []string{"sun"}, "2026-03-08T06:59:59Z", "2026-03-08T07:00:00Z", "2026-03-08T07:30:00Z"},
		{"spring skips nonexistent window", "America/New_York", "02:10", "02:50", []string{"sun"}, "2026-03-08T06:59:59Z", "2026-03-15T06:10:00Z", "2026-03-15T06:50:00Z"},
		{"fall first part", "America/New_York", "01:30", "02:30", []string{"sun"}, "2026-11-01T05:40:00Z", "2026-11-01T05:30:00Z", "2026-11-01T06:00:00Z"},
		{"fall second part", "America/New_York", "01:30", "02:30", []string{"sun"}, "2026-11-01T06:00:00Z", "2026-11-01T06:30:00Z", "2026-11-01T07:30:00Z"},
		{"fall merges continuous occurrence", "America/New_York", "01:00", "02:30", []string{"sun"}, "2026-11-01T06:00:00Z", "2026-11-01T05:00:00Z", "2026-11-01T07:30:00Z"},
		{"half hour offset change", "Australia/Lord_Howe", "02:10", "03:00", []string{"sun"}, "2026-10-03T15:00:00Z", "2026-10-03T15:30:00Z", "2026-10-03T16:00:00Z"},
		{"missing service date", "Pacific/Apia", "09:00", "10:00", []string{"fri"}, "2011-12-29T20:00:00Z", "2012-01-05T19:00:00Z", "2012-01-05T20:00:00Z"},
		{"rollback enters prior weekday", "America/St_Johns", "23:05", "23:35", []string{"sat"}, "2009-11-01T02:30:30Z", "2009-11-01T02:35:00Z", "2009-11-01T03:05:00Z"},
		{"rollback splits overnight window", "America/St_Johns", "23:05", "00:00", []string{"fri", "sat"}, "2009-11-01T02:30:30Z", "2009-11-01T02:35:00Z", "2009-11-01T03:30:00Z"},
		{"extended daylight rules at year end", "America/New_York", "08:00", "10:00", []string{"sat"}, "2044-12-31T12:00:00Z", "2044-12-31T13:00:00Z", "2044-12-31T15:00:00Z"},
		{"extended overnight window spans UTC years", "America/New_York", "18:00", "21:00", []string{"sat"}, "2045-01-01T00:30:00Z", "2044-12-31T23:00:00Z", "2045-01-01T02:00:00Z"},
		{"extended southern daylight rules at year end", "Australia/Sydney", "16:00", "18:00", []string{"sat"}, "2044-12-31T04:30:00Z", "2044-12-31T05:00:00Z", "2044-12-31T07:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matcher, err := CompileSchedule(Schedule{TimeZone: tc.zone, Start: tc.wallStart, End: tc.wallEnd, Days: tc.days})
			if err != nil {
				t.Fatal(err)
			}
			at, start, end := appearanceTestTime(t, tc.at), appearanceTestTime(t, tc.start), appearanceTestTime(t, tc.end)
			gotStart, gotEnd := matcher.Window(at)
			if !gotStart.Equal(start) || !gotEnd.Equal(end) {
				t.Fatalf("Window(%s) = [%s, %s), want [%s, %s)", at, gotStart, gotEnd, start, end)
			}
			if !matcher.ActiveAt(start) || !matcher.ActiveAt(end.Add(-time.Nanosecond)) || matcher.ActiveAt(end) {
				t.Fatalf("Window disagrees with ActiveAt around [%s, %s)", start, end)
			}
		})
	}
}

func appearanceExcludedMondays(start time.Time) []string {
	dates := make([]string, MaxScheduleDates)
	for i := range dates {
		dates[i] = start.AddDate(0, 0, i*7).Format(time.DateOnly)
	}
	return dates
}

func TestScheduleWindowSkipsBoundedExceptionsWithoutAllocating(t *testing.T) {
	monday := appearanceTestTime(t, "2026-12-28T09:00:00Z")
	matcher, err := CompileSchedule(Schedule{
		TimeZone: "UTC", Start: "09:00", End: "18:00", Days: []string{"mon"}, ExcludeDates: appearanceExcludedMondays(monday),
	})
	if err != nil {
		t.Fatal(err)
	}
	start, end := matcher.Window(monday)
	want := monday.AddDate(0, 0, MaxScheduleDates*7)
	if !start.Equal(want) || !end.Equal(want.Add(9*time.Hour)) {
		t.Fatalf("Window(%s) = [%s, %s), want start at %s", monday, start, end, want)
	}
	if got := testing.AllocsPerRun(100, func() { matcher.Window(monday) }); got != 0 {
		t.Fatalf("calendar search allocated %.2f times per call", got)
	}
}

func BenchmarkAppearanceNext(b *testing.B) {
	const anchor = "2026-12-28T09:00:00Z"
	start := appearanceTestTime(b, anchor)
	weekdays := Schedule{TimeZone: "America/New_York", Start: "09:00", End: "18:00", Days: []string{"mon", "tue", "wed", "thu", "fri"}}
	excluded := Schedule{TimeZone: "America/New_York", Start: "09:00", End: "18:00", Days: []string{"mon"}, ExcludeDates: appearanceExcludedMondays(start)}
	for _, tc := range []struct {
		name string
		rule AppearanceRule
	}{
		{"period", AppearanceRule{ID: "seconds", Mode: "interval", StartAt: anchor, IntervalSeconds: 1}},
		{"random", AppearanceRule{ID: "random", Mode: "random", StartAt: anchor, MinIntervalSeconds: 7, MaxIntervalSeconds: 53}},
		{"weekday", AppearanceRule{ID: "weekday", Mode: "interval", IntervalSeconds: 1800, Calendar: &weekdays}},
		{"exceptions", AppearanceRule{ID: "excluded", Mode: "calendar", Calendar: &excluded}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			plan := appearanceTestPlan(b, tc.rule)
			b.ReportAllocs()
			for b.Loop() {
				plan.Next(start)
			}
		})
	}
}

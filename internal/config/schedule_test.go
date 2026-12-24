package config

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestScheduleActiveAtUsesTimeZoneAndEndExclusive(t *testing.T) {
	schedule := Schedule{TimeZone: "Asia/Shanghai", Start: "09:00", End: "17:30", Days: []string{"mon"}}
	tests := []struct {
		name string
		at   string
		want bool
	}{
		{name: "before start", at: "2026-12-21T00:59:00Z"},
		{name: "start included", at: "2026-12-21T01:00:00Z", want: true},
		{name: "inside", at: "2026-12-21T09:29:00Z", want: true},
		{name: "end excluded", at: "2026-12-21T09:30:00Z"},
		{name: "local weekday differs from UTC", at: "2026-12-20T18:00:00Z"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, test.at)
			if err != nil {
				t.Fatal(err)
			}
			got, err := schedule.ActiveAt(at)
			if err != nil || got != test.want {
				t.Fatalf("ActiveAt(%s) = %v, %v, want %v", test.at, got, err, test.want)
			}
		})
	}
}

func TestScheduleCrossMidnightUsesStartingWeekday(t *testing.T) {
	schedule := Schedule{TimeZone: "UTC", Start: "22:00", End: "02:00", Days: []string{"mon"}}
	tests := []struct {
		at   string
		want bool
	}{
		{at: "2026-12-21T21:59:00Z"},
		{at: "2026-12-21T22:00:00Z", want: true},
		{at: "2026-12-22T01:59:00Z", want: true},
		{at: "2026-12-22T02:00:00Z"},
		{at: "2026-12-23T01:00:00Z"},
	}
	for _, test := range tests {
		at, err := time.Parse(time.RFC3339, test.at)
		if err != nil {
			t.Fatal(err)
		}
		got, err := schedule.ActiveAt(at)
		if err != nil || got != test.want {
			t.Errorf("ActiveAt(%s) = %v, %v, want %v", test.at, got, err, test.want)
		}
	}
}

func TestScheduleValidatesFields(t *testing.T) {
	valid := Schedule{TimeZone: "America/New_York", Start: "08:05", End: "18:00", Days: []string{"mon", "fri"}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	invalid := []Schedule{
		{TimeZone: "", Start: "08:00", End: "18:00", Days: []string{"mon"}},
		{TimeZone: "Local", Start: "08:00", End: "18:00", Days: []string{"mon"}},
		{TimeZone: "local", Start: "08:00", End: "18:00", Days: []string{"mon"}},
		{TimeZone: "UTC", Start: "8:00", End: "18:00", Days: []string{"mon"}},
		{TimeZone: "UTC", Start: "08:00", End: "08:00", Days: []string{"mon"}},
		{TimeZone: "UTC", Start: "08:00", End: "18:00"},
		{TimeZone: "UTC", Start: "08:00", End: "18:00", Days: []string{"monday"}},
		{TimeZone: "UTC", Start: "08:00", End: "18:00", Days: []string{"mon", "mon"}},
		{TimeZone: "UTC", Start: "08:00", End: "18:00", IncludeDates: []string{"2026-02-30"}},
		{TimeZone: "UTC", Start: "08:00", End: "18:00", IncludeDates: []string{"2026-12-24", "2026-12-24"}},
		{TimeZone: "UTC", Start: "08:00", End: "18:00", IncludeDates: []string{"2026-12-24"}, ExcludeDates: []string{"2026-12-24"}},
	}
	for _, schedule := range invalid {
		if err := schedule.Validate(); err == nil {
			t.Errorf("invalid schedule accepted: %+v", schedule)
		}
	}
}

func TestScheduleCalendarDatesAddAndExcludeLocalServiceDates(t *testing.T) {
	schedule := Schedule{
		TimeZone: "America/Los_Angeles", Start: "22:00", End: "02:00",
		Days: []string{"mon"}, IncludeDates: []string{"2026-12-22"}, ExcludeDates: []string{"2026-12-28"},
	}
	tests := []struct {
		name string
		at   string
		want bool
	}{
		{name: "included date permits an otherwise unselected weekday", at: "2026-12-23T06:00:00Z", want: true},
		{name: "included overnight interval belongs to local start date", at: "2026-12-23T09:59:00Z", want: true},
		{name: "included interval end is exclusive", at: "2026-12-23T10:00:00Z"},
		{name: "weekly day is active without explicit inclusion", at: "2026-12-22T06:00:00Z", want: true},
		{name: "after-midnight portion uses prior local service date", at: "2026-12-22T09:59:00Z", want: true},
		{name: "weekly service date end is exclusive", at: "2026-12-22T10:00:00Z"},
		{name: "excluded date suppresses its overnight window", at: "2026-12-29T06:00:00Z"},
		{name: "after-midnight portion of excluded date remains excluded", at: "2026-12-29T09:59:00Z"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, test.at)
			if err != nil {
				t.Fatal(err)
			}
			got, err := schedule.ActiveAt(at)
			if err != nil || got != test.want {
				t.Fatalf("ActiveAt(%s) = %v, %v, want %v", test.at, got, err, test.want)
			}
		})
	}
}

func TestScheduleDateOnlyAndBoundedDateLists(t *testing.T) {
	schedule := Schedule{TimeZone: "UTC", Start: "08:00", End: "09:00", IncludeDates: []string{"2026-12-24"}}
	if err := schedule.Validate(); err != nil {
		t.Fatalf("date-only schedule was rejected: %v", err)
	}
	if err := (Schedule{TimeZone: "UTC", Start: "08:00", End: "09:00", ExcludeDates: []string{"2026-12-24"}}).Validate(); err == nil {
		t.Fatal("exclude-only schedule without weekdays or include_dates was accepted")
	}
	tooMany := Schedule{TimeZone: "UTC", Start: "08:00", End: "09:00", IncludeDates: make([]string, MaxScheduleDates+1)}
	if err := tooMany.Validate(); err == nil {
		t.Fatal("oversized calendar date list was accepted")
	}
}

func TestScheduleUsesLocalWallClockAcrossDST(t *testing.T) {
	spring := Schedule{TimeZone: "America/New_York", Start: "02:30", End: "03:30", Days: []string{"sun"}}
	for _, test := range []struct {
		at   string
		want bool
	}{
		{at: "2026-03-08T06:59:00Z"},
		{at: "2026-03-08T07:00:00Z", want: true}, // 03:00 after the missing 02:30 wall time
		{at: "2026-03-08T07:29:00Z", want: true},
		{at: "2026-03-08T07:30:00Z"},
	} {
		at, err := time.Parse(time.RFC3339, test.at)
		if err != nil {
			t.Fatal(err)
		}
		got, err := spring.ActiveAt(at)
		if err != nil || got != test.want {
			t.Errorf("spring DST ActiveAt(%s) = %v, %v, want %v", test.at, got, err, test.want)
		}
	}

	fallback := Schedule{TimeZone: "America/New_York", Start: "01:30", End: "02:30", Days: []string{"sun"}}
	for _, test := range []struct {
		at   string
		want bool
	}{
		{at: "2026-11-01T05:29:00Z"},
		{at: "2026-11-01T05:30:00Z", want: true}, // first 01:30, EDT
		{at: "2026-11-01T06:30:00Z", want: true}, // repeated 01:30, EST
		{at: "2026-11-01T07:29:00Z", want: true},
		{at: "2026-11-01T07:30:00Z"},
	} {
		at, err := time.Parse(time.RFC3339, test.at)
		if err != nil {
			t.Fatal(err)
		}
		got, err := fallback.ActiveAt(at)
		if err != nil || got != test.want {
			t.Errorf("fall DST ActiveAt(%s) = %v, %v, want %v", test.at, got, err, test.want)
		}
	}
}

func TestScheduleCalendarFieldsRoundTrip(t *testing.T) {
	want := Schedule{TimeZone: "Pacific/Auckland", Start: "22:15", End: "01:45", IncludeDates: []string{"2026-12-31"}, ExcludeDates: []string{"2027-01-01"}}
	yamlData, err := yaml.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var yamlGot Schedule
	if err := yaml.Unmarshal(yamlData, &yamlGot); err != nil || !sameSchedule(yamlGot, want) {
		t.Fatalf("yaml calendar round-trip = %+v, %v", yamlGot, err)
	}
	jsonData, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var jsonGot Schedule
	if err := json.Unmarshal(jsonData, &jsonGot); err != nil || !sameSchedule(jsonGot, want) {
		t.Fatalf("json calendar round-trip = %+v, %v", jsonGot, err)
	}
}

func sameSchedule(left, right Schedule) bool {
	return left.TimeZone == right.TimeZone && left.Start == right.Start && left.End == right.End &&
		slices.Equal(left.Days, right.Days) && slices.Equal(left.IncludeDates, right.IncludeDates) && slices.Equal(left.ExcludeDates, right.ExcludeDates)
}

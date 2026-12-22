package config

import (
	"testing"
	"time"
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
	}
	for _, schedule := range invalid {
		if err := schedule.Validate(); err == nil {
			t.Errorf("invalid schedule accepted: %+v", schedule)
		}
	}
}

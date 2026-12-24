package config

import (
	"fmt"
	"strconv"
	"time"

	_ "time/tzdata"
)

var weekdayNames = [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// ScheduleMatcher holds parsed schedule values for repeated low-cost checks.
type ScheduleMatcher struct {
	location     *time.Location
	start        int
	end          int
	days         uint8
	includeDates map[string]struct{}
	excludeDates map[string]struct{}
}

const MaxScheduleDates = 64

// CompileSchedule validates and parses the IANA timezone, local time window,
// weekday list, and bounded local calendar exceptions. Equal start and end
// times are rejected as ambiguous.
func CompileSchedule(s Schedule) (*ScheduleMatcher, error) {
	if s.TimeZone == "" || s.TimeZone == "Local" {
		return nil, fmt.Errorf("timezone must be a valid IANA timezone")
	}
	location, err := time.LoadLocation(s.TimeZone)
	if err != nil {
		return nil, fmt.Errorf("timezone must be a valid IANA timezone")
	}
	start, err := parseScheduleMinute(s.Start)
	if err != nil {
		return nil, fmt.Errorf("start must use HH:MM in 24-hour time")
	}
	end, err := parseScheduleMinute(s.End)
	if err != nil {
		return nil, fmt.Errorf("end must use HH:MM in 24-hour time")
	}
	if start == end {
		return nil, fmt.Errorf("start and end must differ")
	}
	var days uint8
	for _, day := range s.Days {
		index := weekdayIndex(day)
		if index < 0 {
			return nil, fmt.Errorf("days must use sun, mon, tue, wed, thu, fri, or sat")
		}
		bit := uint8(1 << index)
		if days&bit != 0 {
			return nil, fmt.Errorf("days contains duplicate weekday %q", day)
		}
		days |= bit
	}
	if len(s.IncludeDates) > MaxScheduleDates || len(s.ExcludeDates) > MaxScheduleDates {
		return nil, fmt.Errorf("each calendar date list may contain at most %d entries", MaxScheduleDates)
	}
	if len(s.Days) == 0 && len(s.IncludeDates) == 0 {
		return nil, fmt.Errorf("days must contain a weekday or include_dates must contain a date")
	}
	includeDates, err := parseScheduleDates(s.IncludeDates, "include_dates")
	if err != nil {
		return nil, err
	}
	excludeDates, err := parseScheduleDates(s.ExcludeDates, "exclude_dates")
	if err != nil {
		return nil, err
	}
	for date := range includeDates {
		if _, excluded := excludeDates[date]; excluded {
			return nil, fmt.Errorf("calendar date %q cannot be both included and excluded", date)
		}
	}
	return &ScheduleMatcher{location: location, start: start, end: end, days: days, includeDates: includeDates, excludeDates: excludeDates}, nil
}

// Validate checks the schedule without retaining parsed state.
func (s Schedule) Validate() error {
	_, err := CompileSchedule(s)
	return err
}

// ActiveAt reports whether local wall time is inside the configured daily
// interval. The end is exclusive. A cross-midnight interval belongs to the
// weekday on which it started, including its after-midnight portion.
func (s Schedule) ActiveAt(at time.Time) (bool, error) {
	matcher, err := CompileSchedule(s)
	if err != nil {
		return false, err
	}
	return matcher.ActiveAt(at), nil
}

// ActiveAt reports whether local wall time is inside a compiled daily interval.
func (m *ScheduleMatcher) ActiveAt(at time.Time) bool {
	local := at.In(m.location)
	minute := local.Hour()*60 + local.Minute()
	serviceDate := local
	if m.start < m.end {
		if minute < m.start || minute >= m.end {
			return false
		}
	} else if minute >= m.start {
		// The service date is the calendar date on which this overnight
		// window started.
	} else if minute < m.end {
		serviceDate = time.Date(local.Year(), local.Month(), local.Day()-1, 12, 0, 0, 0, m.location)
	} else {
		return false
	}
	date := serviceDate.Format(time.DateOnly)
	if _, excluded := m.excludeDates[date]; excluded {
		return false
	}
	if _, included := m.includeDates[date]; included {
		return true
	}
	return m.includes(serviceDate.Weekday())
}

func parseScheduleDates(values []string, field string) (map[string]struct{}, error) {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		parsed, err := time.Parse(time.DateOnly, value)
		if err != nil || parsed.Format(time.DateOnly) != value {
			return nil, fmt.Errorf("%s entries must use a real ISO date in YYYY-MM-DD form", field)
		}
		if _, exists := result[value]; exists {
			return nil, fmt.Errorf("%s contains duplicate date %q", field, value)
		}
		result[value] = struct{}{}
	}
	return result, nil
}

func parseScheduleMinute(value string) (int, error) {
	if len(value) != 5 || value[2] != ':' {
		return 0, fmt.Errorf("invalid schedule time")
	}
	for _, index := range []int{0, 1, 3, 4} {
		if value[index] < '0' || value[index] > '9' {
			return 0, fmt.Errorf("invalid schedule time")
		}
	}
	hour, err := strconv.Atoi(value[:2])
	if err != nil || hour < 0 || hour > 23 {
		return 0, fmt.Errorf("invalid schedule hour")
	}
	minute, err := strconv.Atoi(value[3:])
	if err != nil || minute < 0 || minute > 59 {
		return 0, fmt.Errorf("invalid schedule minute")
	}
	return hour*60 + minute, nil
}

func (m *ScheduleMatcher) includes(day time.Weekday) bool {
	return m.days&(1<<int(day)) != 0
}

func weekdayIndex(day string) int {
	for index, name := range weekdayNames {
		if day == name {
			return index
		}
	}
	return -1
}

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
	location *time.Location
	start    int
	end      int
	days     uint8
}

// CompileSchedule validates and parses the IANA timezone, local time window,
// and weekday list. Equal start and end times are rejected as ambiguous.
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
	if len(s.Days) == 0 {
		return nil, fmt.Errorf("days must contain at least one weekday")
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
	return &ScheduleMatcher{location: location, start: start, end: end, days: days}, nil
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
	if m.start < m.end {
		return minute >= m.start && minute < m.end && m.includes(local.Weekday())
	}
	if minute >= m.start {
		return m.includes(local.Weekday())
	}
	if minute < m.end {
		return m.includes(previousWeekday(local.Weekday()))
	}
	return false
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

func previousWeekday(day time.Weekday) time.Weekday {
	return time.Weekday((int(day) + 6) % len(weekdayNames))
}

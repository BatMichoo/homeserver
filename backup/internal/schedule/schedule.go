// Package schedule decides when the nightly backup runs next.
package schedule

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseAt reads a time of day like "03:00" or "3:5" into an hour and minute.
func ParseAt(s string) (hour, min int, err error) {
	h, m, ok := strings.Cut(s, ":")
	if !ok {
		return 0, 0, fmt.Errorf("time of day %q: want HH:MM", s)
	}
	hour, err = strconv.Atoi(h)
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, fmt.Errorf("time of day %q: hour must be 0-23", s)
	}
	min, err = strconv.Atoi(m)
	if err != nil || min < 0 || min > 59 {
		return 0, 0, fmt.Errorf("time of day %q: minute must be 0-59", s)
	}
	return hour, min, nil
}

// NextRun returns when the next backup should start. When there has been no
// successful backup (lastSuccess is the zero value) or the last one is
// older than the most recent hour:min at or before now, that night was
// missed, so it returns a minute from now: a server that was off at night,
// or restarted before a late run's next night came round, catches up soon
// after it starts. Otherwise it returns the next hour:min in now's location
// that is strictly after now. The dates are built with time.Date, so a
// daylight saving change cannot skip or repeat a night.
func NextRun(now time.Time, hour, min int, lastSuccess time.Time) time.Time {
	slot := time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, now.Location())
	if slot.After(now) {
		slot = time.Date(now.Year(), now.Month(), now.Day()-1, hour, min, 0, 0, now.Location())
	}
	if lastSuccess.IsZero() || lastSuccess.Before(slot) {
		return now.Add(time.Minute)
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, now.Location())
	if !next.After(now) {
		next = time.Date(now.Year(), now.Month(), now.Day()+1, hour, min, 0, 0, now.Location())
	}
	return next
}

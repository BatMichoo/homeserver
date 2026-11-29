package deployer

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestNextCheckOnTheClock(t *testing.T) {
	loc := time.FixedZone("EET", 2*3600)
	at := func(d, h, m, s int) time.Time { return time.Date(2026, 11, d, h, m, s, 0, loc) }
	for _, c := range []struct {
		now   time.Time
		every time.Duration
		want  time.Time
	}{
		{at(29, 10, 7, 0), 30 * time.Minute, at(29, 10, 30, 0)},
		{at(29, 10, 30, 0), 30 * time.Minute, at(29, 11, 0, 0)}, // strictly after
		{at(29, 10, 29, 59), 30 * time.Minute, at(29, 10, 30, 0)},
		{at(29, 23, 50, 0), 30 * time.Minute, at(30, 0, 0, 0)},
		{at(29, 10, 7, 0), time.Hour, at(29, 11, 0, 0)},
		{at(29, 10, 7, 0), 45 * time.Minute, at(29, 10, 30, 0)},  // 9:45, 10:30 from midnight
		{at(29, 10, 7, 0), 0, at(29, 10, 7, 0).Add(time.Minute)}, // nonsense interval: a minute
	} {
		assert.Equal(t, c.want, NextCheck(c.now, c.every), "%s every %s", c.now.Format("15:04:05"), c.every)
	}
}

func TestNextCheckStartsAgainAtMidnight(t *testing.T) {
	loc := time.FixedZone("EET", 2*3600)
	// 7 hours doesn't divide a day: 21:00, then midnight, not 04:00.
	assert.Equal(t, time.Date(2026, 11, 30, 0, 0, 0, 0, loc),
		NextCheck(time.Date(2026, 11, 29, 21, 0, 0, 0, loc), 7*time.Hour))
}

func TestNextWakeSoonerWhileWaitingForCI(t *testing.T) {
	loc := time.FixedZone("EET", 2*3600)
	now := time.Date(2026, 11, 29, 13, 30, 1, 0, loc)
	assert.Equal(t, time.Date(2026, 11, 29, 14, 0, 0, 0, loc), NextWake(now, 30*time.Minute, false))
	assert.Equal(t, now.Add(CIRecheck), NextWake(now, 30*time.Minute, true), "CI may finish seconds later")
	late := time.Date(2026, 11, 29, 13, 59, 0, 0, loc)
	assert.Equal(t, time.Date(2026, 11, 29, 14, 0, 0, 0, loc), NextWake(late, 30*time.Minute, true), "the regular check is sooner")
}

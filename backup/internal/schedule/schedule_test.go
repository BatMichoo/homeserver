package schedule

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNextRunToday(t *testing.T) {
	now := time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC)
	last := time.Date(2026, 6, 9, 3, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2026, 6, 10, 3, 0, 0, 0, time.UTC), NextRun(now, 3, 0, last))
}

func TestNextRunTomorrow(t *testing.T) {
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	last := time.Date(2026, 6, 10, 3, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2026, 6, 11, 3, 0, 0, 0, time.UTC), NextRun(now, 3, 0, last))
}

func TestNextRunCatchUp(t *testing.T) {
	now := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)
	assert.Equal(t, now.Add(time.Minute), NextRun(now, 3, 0, now.Add(-30*time.Hour)))
	assert.Equal(t, now.Add(time.Minute), NextRun(now, 3, 0, time.Time{}))
}

// Yesterday's backup ran late (it waited for the lock, or was an hourly
// retry), and the service restarts after today's 03:00 but before it ran:
// today's backup is still due, so it catches up.
func TestNextRunCatchUpAfterLateRun(t *testing.T) {
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	last := time.Date(2026, 6, 9, 5, 0, 0, 0, time.UTC)
	assert.Equal(t, now.Add(time.Minute), NextRun(now, 3, 0, last))
}

// A backup after today's 03:00 (a late run or a catch-up) covers today.
func TestNextRunAfterTodaysSlotWaitsForTomorrow(t *testing.T) {
	now := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)
	last := time.Date(2026, 6, 10, 5, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2026, 6, 11, 3, 0, 0, 0, time.UTC), NextRun(now, 3, 0, last))
}

func TestNextRunDST(t *testing.T) {
	sofia, err := time.LoadLocation("Europe/Sofia")
	require.NoError(t, err)

	// Clocks go back on 2026-10-25 (04:00 becomes 03:00). The 03:00 hour
	// happens twice; there must still be exactly one run that night.
	last := time.Date(2026, 10, 24, 3, 0, 0, 0, sofia)
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, sofia)
	run := NextRun(now, 3, 0, last)
	assert.Equal(t, time.Date(2026, 10, 25, 3, 0, 0, 0, sofia), run)
	next := NextRun(run, 3, 0, run)
	assert.Equal(t, time.Date(2026, 10, 26, 3, 0, 0, 0, sofia), next)

	// Clocks go forward on 2026-03-29 (03:00 becomes 04:00). 03:00 does not
	// exist that night; there must still be one run.
	last = time.Date(2026, 3, 28, 3, 0, 0, 0, sofia)
	now = time.Date(2026, 3, 28, 12, 0, 0, 0, sofia)
	run = NextRun(now, 3, 0, last)
	assert.Equal(t, 29, run.Day())
	assert.Equal(t, time.March, run.Month())
	next = NextRun(run, 3, 0, run)
	assert.Equal(t, 30, next.Day())
	assert.Equal(t, 3, next.Hour())
}

func TestParseAt(t *testing.T) {
	h, m, err := ParseAt("03:00")
	require.NoError(t, err)
	assert.Equal(t, 3, h)
	assert.Equal(t, 0, m)

	h, m, err = ParseAt("3:5")
	require.NoError(t, err)
	assert.Equal(t, 3, h)
	assert.Equal(t, 5, m)

	for _, bad := range []string{"24:00", "ab", "", "12:60", "-1:00", "1:2:3"} {
		_, _, err := ParseAt(bad)
		assert.Error(t, err, bad)
	}
}

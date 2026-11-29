package deployer

import "time"

// NextCheck is when to look for updates next: the first time after now
// that is a whole number of every-long steps from now's midnight, so a
// 30-minute interval checks at :00 and :30 whenever the deployer started.
// Every day starts again at midnight.
// An interval under a minute counts as a minute from now.
func NextCheck(now time.Time, every time.Duration) time.Time {
	if every < time.Minute {
		return now.Add(time.Minute)
	}
	y, m, d := now.Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	steps := now.Sub(midnight)/every + 1
	next := midnight.Add(steps * every)
	// An interval that doesn't divide a day starts again at midnight.
	if tomorrow := time.Date(y, m, d+1, 0, 0, 0, 0, now.Location()); next.After(tomorrow) {
		return tomorrow
	}
	return next
}

// CIRecheck is how soon to look again while a commit waits for its CI:
// CI often finishes moments after a check, and the regular one could be
// half an hour away.
const CIRecheck = 2 * time.Minute

// NextWake is when the deployer's loop runs next: the regular check on the
// clock, or sooner (CIRecheck) while a commit waits for its CI.
func NextWake(now time.Time, every time.Duration, waitingForCI bool) time.Time {
	next := NextCheck(now, every)
	if soon := now.Add(CIRecheck); waitingForCI && soon.Before(next) {
		return soon
	}
	return next
}

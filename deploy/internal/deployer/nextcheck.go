package deployer

import "time"

// NextCheck is when to look for updates next: the first time after now
// that is a whole number of every-long steps from now's midnight, so a
// 30-minute interval checks at :00 and :30 whenever the deployer started.
// An interval under a minute counts as a minute from now.
func NextCheck(now time.Time, every time.Duration) time.Time {
	if every < time.Minute {
		return now.Add(time.Minute)
	}
	y, m, d := now.Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	steps := now.Sub(midnight)/every + 1
	return midnight.Add(steps * every)
}

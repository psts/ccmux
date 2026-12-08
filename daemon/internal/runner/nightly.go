package runner

import "time"

// lastRefreshAt is the most recent local hour:00 at or before now, in
// now's own zone: today's once it has passed, else yesterday's. A day
// whose hour does not exist (a DST jump over it) has it where time.Date
// puts it, the hour after the jump.
func lastRefreshAt(now time.Time, hour int) time.Time {
	y, m, d := now.Date()
	at := time.Date(y, m, d, hour, 0, 0, 0, now.Location())
	if at.After(now) {
		at = time.Date(y, m, d-1, hour, 0, 0, 0, now.Location())
	}
	return at
}

// nextRefreshAt is the first local hour:00 after now.
func nextRefreshAt(now time.Time, hour int) time.Time {
	y, m, d := lastRefreshAt(now, hour).Date()
	return time.Date(y, m, d+1, hour, 0, 0, 0, now.Location())
}

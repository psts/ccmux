package runner

import (
	"testing"
	"time"
)

func TestLastRefreshAt(t *testing.T) {
	sthlm, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, sthlm) }
	for name, c := range map[string]struct {
		now        time.Time
		hour       int
		last, next time.Time
	}{
		"just after midnight":   {at(2026, 12, 8, 0, 5), 0, at(2026, 12, 8, 0, 0), at(2026, 12, 9, 0, 0)},
		"just before midnight":  {at(2026, 12, 8, 23, 59), 0, at(2026, 12, 8, 0, 0), at(2026, 12, 9, 0, 0)},
		"exactly at the hour":   {at(2026, 12, 8, 0, 0), 0, at(2026, 12, 8, 0, 0), at(2026, 12, 9, 0, 0)},
		"before the hour":       {at(2026, 12, 8, 2, 0), 3, at(2026, 12, 7, 3, 0), at(2026, 12, 8, 3, 0)},
		"after the hour":        {at(2026, 12, 8, 4, 0), 3, at(2026, 12, 8, 3, 0), at(2026, 12, 9, 3, 0)},
		"hour 23, before it":    {at(2026, 12, 8, 22, 0), 23, at(2026, 12, 7, 23, 0), at(2026, 12, 8, 23, 0)},
		"hour 23, after it":     {at(2026, 12, 8, 23, 30), 23, at(2026, 12, 8, 23, 0), at(2026, 12, 9, 23, 0)},
		"over a month's end":    {at(2027, 1, 1, 0, 30), 2, at(2026, 12, 31, 2, 0), at(2027, 1, 1, 2, 0)},
		"spring forward, after": {at(2026, 3, 29, 12, 0), 0, at(2026, 3, 29, 0, 0), at(2026, 3, 30, 0, 0)},
		"fall back, after":      {at(2026, 10, 25, 12, 0), 0, at(2026, 10, 25, 0, 0), at(2026, 10, 26, 0, 0)},
		// 02:00 does not exist on 29 March in Stockholm: the clock goes 01:59 → 03:00.
		"the hour skipped":  {at(2026, 3, 29, 4, 0), 2, time.Date(2026, 3, 29, 3, 0, 0, 0, sthlm), at(2026, 3, 30, 2, 0)},
		"before the jump":   {at(2026, 3, 29, 1, 0), 2, at(2026, 3, 28, 2, 0), time.Date(2026, 3, 29, 3, 0, 0, 0, sthlm)},
		"the day after DST": {at(2026, 3, 30, 1, 0), 2, time.Date(2026, 3, 29, 3, 0, 0, 0, sthlm), at(2026, 3, 30, 2, 0)},
	} {
		if got := lastRefreshAt(c.now, c.hour); !got.Equal(c.last) {
			t.Errorf("%s: last %v, want %v", name, got, c.last)
		}
		if got := nextRefreshAt(c.now, c.hour); !got.Equal(c.next) {
			t.Errorf("%s: next %v, want %v", name, got, c.next)
		}
	}
}

package main

import "testing"

// -session-refresh-hour: an hour 0-23 turns the nightly restart on at it;
// -1, or anything outside a day, turns it off.
func TestNightlyRefresh(t *testing.T) {
	for hour, want := range map[int]bool{0: true, 3: true, 23: true, -1: false, 24: false} {
		on, h := nightlyRefresh(hour)
		if on != want || (on && h != hour) {
			t.Errorf("hour %d: on %v at %d, want on %v", hour, on, h, want)
		}
	}
}

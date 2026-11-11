package model

import (
	"strconv"
	"time"
)

// FormatSince renders how long an agent has been in its status the way a
// card shows it: 45s, 12m, 3h, 2d. It rounds down, so a card never claims
// more time than has passed; a negative duration (clock skew) shows as 0s.
func FormatSince(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(max(d, 0)/time.Second)) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d"
}

// FormatUntil is when something ends, as a card says it: the clock time on
// from's day, the weekday within the week, else the date. It is relative
// to from, when the intent was set, not now, so it doesn't change while it
// shows.
func FormatUntil(until, from time.Time) string {
	u, f := until.Local(), from.Local()
	fy, fm, fd := f.Date()
	uy, um, ud := u.Date()
	switch {
	case fy == uy && fm == um && fd == ud:
		return u.Format("15:04")
	case u.Sub(f) < 6*24*time.Hour:
		return u.Format("Mon 15:04")
	}
	return u.Format("Jan 2 15:04")
}

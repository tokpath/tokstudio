package usage

import "time"

// ReviewWindowStart subtracts a UTC calendar month, clamping dates such as
// March 31 to the last day of February.
func ReviewWindowStart(end time.Time) time.Time {
	end = end.UTC()
	last := time.Date(end.Year(), end.Month(), 0, end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), time.UTC)
	return time.Date(last.Year(), last.Month(), min(last.Day(), end.Day()), end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), time.UTC)
}

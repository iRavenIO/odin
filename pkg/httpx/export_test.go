package httpx

import "time"

// Ticks gives the renewing of a claim its times, until the returned function is called.
func Ticks(c <-chan time.Time) func() {
	was := ticks
	ticks = func() (<-chan time.Time, func()) { return c, func() {} }
	return func() { ticks = was }
}

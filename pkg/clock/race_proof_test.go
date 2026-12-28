package clock

import (
	"sync"
	"testing"
)

// A race on purpose: it shows that the job turns red. It never goes to main.
func TestRaceOnPurpose(t *testing.T) {
	n := 0
	var all sync.WaitGroup
	for range 2 {
		all.Go(func() {
			for range 1000 {
				n++
			}
		})
	}
	all.Wait()
	t.Log(n)
}

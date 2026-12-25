// Package par spreads work over the CPUs when there is enough of it to be
// worth it. A panic in that work reaches the caller, as if the work had run
// on the calling goroutine.
package par

import (
	"runtime"
	"sync"
	"sync/atomic"
)

// chunk is the number of iterations a worker takes at a time. Shorter loops
// run on the calling goroutine.
const chunk = 32

// Each calls f(i) for every i in [0, n), possibly at the same time, and
// returns when all calls have returned. If several panic, the first panic
// reaches the caller, except that one whose value has a Secondary method that
// returns true gives way to any other.
func Each(n int, f func(i int)) {
	each(n, chunk, f)
}

// Both calls f and g, possibly at the same time. It treats panics like Each.
func Both(f, g func()) {
	each(2, 1, func(i int) {
		if i == 0 {
			f()
		} else {
			g()
		}
	})
}

func each(n, chunk int, f func(i int)) {
	workers := min(runtime.GOMAXPROCS(0), (n+chunk-1)/chunk)
	if workers <= 1 {
		for i := range n {
			f(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	var mu sync.Mutex
	var panicked any
	for range workers {
		wg.Go(func() {
			defer func() {
				if p := recover(); p != nil {
					mu.Lock()
					defer mu.Unlock()
					if panicked == nil || secondary(panicked) {
						panicked = p
					}
				}
			}()
			for {
				end := int(next.Add(int64(chunk)))
				if end-chunk >= n {
					return
				}
				for i := end - chunk; i < min(end, n); i++ {
					f(i)
				}
			}
		})
	}
	wg.Wait()
	if panicked != nil {
		panic(panicked)
	}
}

func secondary(p any) bool {
	s, ok := p.(interface{ Secondary() bool })
	return ok && s.Secondary()
}

package par

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestEachCallsEveryIndexOnce(t *testing.T) {
	for _, n := range []int{0, 1, chunk, chunk + 1, 10*chunk + 7} {
		calls := make([]atomic.Int32, n)
		Each(n, func(i int) { calls[i].Add(1) })
		for i := range calls {
			if c := calls[i].Load(); c != 1 {
				t.Fatalf("n=%d: f(%d) called %d times", n, i, c)
			}
		}
	}
}

type consequence struct{}

func (consequence) Secondary() bool { return true }

func TestPanicsReachTheCaller(t *testing.T) {
	recovered := func(f func()) (p any) {
		defer func() { p = recover() }()
		f()
		return nil
	}
	for _, n := range []int{5, 10 * chunk} {
		got := recovered(func() {
			Each(n, func(i int) {
				if i == n-1 {
					panic("boom")
				}
			})
		})
		if got != "boom" {
			t.Errorf("Each(%d) panicked with %v, want boom", n, got)
		}
	}
	if got := recovered(func() { Both(func() {}, func() { panic("boom") }) }); got != "boom" {
		t.Errorf("Both panicked with %v, want boom", got)
	}

	// Every worker panics, the last one with the cause.
	var started atomic.Int32
	n := runtime.GOMAXPROCS(0) * chunk
	got := recovered(func() {
		Each(n, func(int) {
			if int(started.Add(1)) == runtime.GOMAXPROCS(0) {
				time.Sleep(5 * time.Millisecond)
				panic("cause")
			}
			for int(started.Load()) < runtime.GOMAXPROCS(0) {
				runtime.Gosched()
			}
			panic(consequence{})
		})
	})
	if got != "cause" {
		t.Errorf("Each panicked with %v, want cause", got)
	}
}

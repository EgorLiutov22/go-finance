package breaker

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newTest(n int) (*Breaker, *clock) {
	c := &clock{t: time.Unix(0, 0)}
	return New(n, 5*time.Second).WithClock(c.now), c
}
func call(b *Breaker, ok bool) (allowed bool) {
	if !b.Allow() {
		return false
	}
	if ok {
		b.Success()
	} else {
		b.Failure()
	}
	return true
}

func TestBreakerTransitions(t *testing.T) {
	b, clk := newTest(3)
	steps := []struct {
		name        string
		advance     time.Duration
		ok          bool
		wantAllowed bool
		wantState   State
	}{
		{"fail 1", 0, false, true, Closed},
		{"fail 2", 0, false, true, Closed},
		{"success resets counter", 0, true, true, Closed},
		{"fail 1 again", 0, false, true, Closed},
		{"fail 2 again", 0, false, true, Closed},
		{"fail 3 opens", 0, false, true, Open},
		{"open: bypass", time.Second, true, false, Open},
		{"cooldown passed: probe fails → open", 5 * time.Second, false, true, Open},
		{"open again: bypass", time.Second, true, false, Open},
		{"probe succeeds → closed", 5 * time.Second, true, true, Closed},
		{"closed: one failure does not open", 0, false, true, Closed},
	}
	for _, st := range steps {
		clk.advance(st.advance)
		if got := call(b, st.ok); got != st.wantAllowed {
			t.Fatalf("%s: allowed=%v", st.name, got)
		}
		if b.State() != st.wantState {
			t.Fatalf("%s: state=%v want %v", st.name, b.State(), st.wantState)
		}
	}
}

func TestHalfOpenAllowsExactlyOneProbe(t *testing.T) {
	b, clk := newTest(1)
	call(b, false) // open
	clk.advance(6 * time.Second)

	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b.Allow() {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 1 {
		t.Fatalf("probes allowed = %d, want 1", allowed.Load())
	}
	if b.State() != HalfOpen {
		t.Fatalf("state = %v", b.State())
	}
	b.Success()
	if b.State() != Closed || !b.Allow() {
		t.Fatal("breaker must close after a successful probe")
	}
}

func TestOnStateChange(t *testing.T) {
	b, clk := newTest(2)
	var got []string
	b.OnStateChange(func(from, to State) { got = append(got, from.String()+"->"+to.String()) })
	call(b, false)
	call(b, false)
	clk.advance(5 * time.Second)
	call(b, true)
	want := []string{"closed->open", "open->half-open", "half-open->closed"}
	if len(got) != len(want) {
		t.Fatalf("transitions = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("transitions = %v, want %v", got, want)
		}
	}
}

func TestIgnoreReleasesProbe(t *testing.T) {
	b, clk := newTest(1)
	call(b, false)
	clk.advance(6 * time.Second)
	if !b.Allow() {
		t.Fatal("probe expected")
	}
	if b.Allow() {
		t.Fatal("second probe must wait")
	}
	b.Ignore() // the caller gave up
	if b.State() != HalfOpen || !b.Allow() {
		t.Fatal("after Ignore a new probe is allowed and state is unchanged")
	}
}

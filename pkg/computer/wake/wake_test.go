package wake

import (
	"testing"
	"time"
)

func TestSlept(t *testing.T) {
	cases := []struct {
		name            string
		monotonic, wall time.Duration
		want            bool
	}{
		{"an ordinary tick", Interval, Interval, false},
		{"a slightly late tick", Interval + time.Second, Interval + time.Second, false},
		{"clock sync stepped the wall clock a little", Interval, Interval + time.Second, false},
		{"a suspend (Linux, macOS)", Interval, 2 * time.Hour, true},
		{"a suspend the monotonic clock counted (Windows)", time.Hour, time.Hour, true},
	}
	for _, c := range cases {
		if got := slept(c.monotonic, c.wall); got != c.want {
			t.Errorf("%s: slept = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWokeTellsEachSubscriberOnce(t *testing.T) {
	w := New()
	first, stopFirst := w.Subscribe()
	defer stopFirst()
	second, stopSecond := w.Subscribe()
	defer stopSecond()
	w.Woke()
	w.Woke()
	for _, woke := range []<-chan struct{}{first, second} {
		select {
		case <-woke:
		default:
			t.Fatal("a subscriber was not told")
		}
		select {
		case <-woke:
			t.Fatal("two wakes before a read were told twice")
		default:
		}
	}
}

func TestNilWatcherNeverWakes(t *testing.T) {
	var w *Watcher
	woke, stop := w.Subscribe()
	defer stop()
	w.Woke()
	select {
	case <-woke:
		t.Fatal("a nil watcher woke a subscriber")
	default:
	}
}

func TestStoppedSubscriptionIsNotTold(t *testing.T) {
	w := New()
	woke, stop := w.Subscribe()
	stop()
	w.Woke()
	select {
	case <-woke:
		t.Fatal("a stopped subscription was told")
	default:
	}
}

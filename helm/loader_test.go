package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestLoader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reads, late atomic.Int64
		l := newLoader[int64](t.Context(), 3*time.Second, func() { late.Add(1) })
		slow := func(d time.Duration, err error) func(context.Context) (int64, error) {
			return func(context.Context) (int64, error) { time.Sleep(d); return reads.Add(1), err }
		}
		check := func(what string, wantValue int64, wantOK bool, wantErr bool, load func(context.Context) (int64, error)) {
			t.Helper()
			v, ok, err := l.get("k", 10*time.Second, load)
			if v != wantValue || ok != wantOK || (err != nil) != wantErr {
				t.Errorf("%s: %d, %v, %v", what, v, ok, err)
			}
		}
		check("a quick read", 1, true, false, slow(time.Second, nil))
		check("kept", 1, true, false, slow(0, nil))
		time.Sleep(11 * time.Second)
		check("a slow read shows the old value", 1, true, false, slow(5*time.Second, nil))
		if late.Load() != 0 {
			t.Error("late before the read ended")
		}
		time.Sleep(3 * time.Second)
		if late.Load() != 1 {
			t.Errorf("late %d times", late.Load())
		}
		check("and then the new one", 2, true, false, slow(0, nil))

		l.drop()
		check("nothing yet", 0, false, false, slow(5*time.Second, nil))
		check("joins the running read", 3, true, false, slow(0, nil))
		l.drop()
		check("a failure", 4, true, true, slow(0, errors.New("boom")))
		time.Sleep(3 * time.Second)
		check("is retried soon", 5, true, false, slow(0, nil))
	})
}

// What was read before a change never shows after it.
func TestLoaderDropsARunningRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLoader[string](t.Context(), time.Second, func() {})
		_, _, _ = l.get("k", time.Minute, func(context.Context) (string, error) { time.Sleep(5 * time.Second); return "before", nil })
		l.drop()
		v, ok, _ := l.get("k", time.Minute, func(context.Context) (string, error) { return "after", nil })
		time.Sleep(10 * time.Second)
		if again, _, _ := l.get("k", time.Minute, nil); v != "after" || !ok || again != "after" {
			t.Errorf("%q, then %q", v, again)
		}
	})
}

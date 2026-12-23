package main

import (
	"context"
	"sync"
	"time"
)

// loader reads things of the cluster for the panel's views. Flint waits five
// seconds for a view and a cluster behind a VPN can take longer, so a read runs
// in the background, once per key however many views want it: a view gets the
// result if it comes soon, else what was read before, and is drawn again when
// the read ends.
type loader[T any] struct {
	ctx      context.Context // ends at shutdown
	patience time.Duration   // how long a view waits
	onLate   func()          // a read ended that a view stopped waiting for

	mu      sync.Mutex
	entries map[string]*entry[T]
}

type entry[T any] struct {
	value T
	err   error
	at    time.Time     // when the last read ended; zero before that
	busy  chan struct{} // closed when the running read ends; nil without one
	late  bool
}

// maxEntries bounds what is kept; past it the loader starts over.
const maxEntries = 200

// errorAge: a failed read is tried again soon, whatever maxAge says.
const errorAge = 2 * time.Second

func newLoader[T any](ctx context.Context, patience time.Duration, onLate func()) *loader[T] {
	return &loader[T]{ctx: ctx, patience: patience, onLate: onLate, entries: map[string]*entry[T]{}}
}

// get is the value for key, read with load unless the last read is younger
// than maxAge. ok is false while the first read still runs.
func (l *loader[T]) get(key string, maxAge time.Duration, load func(context.Context) (T, error)) (value T, ok bool, err error) {
	l.mu.Lock()
	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= maxEntries {
			l.entries = map[string]*entry[T]{}
		}
		e = &entry[T]{}
		l.entries[key] = e
	}
	if e.err != nil {
		maxAge = min(maxAge, errorAge)
	}
	if e.busy == nil {
		if !e.at.IsZero() && time.Since(e.at) < maxAge {
			defer l.mu.Unlock()
			return e.value, true, e.err
		}
		e.busy = make(chan struct{})
		go l.read(e, load)
	}
	busy := e.busy
	l.mu.Unlock()

	t := time.NewTimer(l.patience)
	defer t.Stop()
	select {
	case <-busy:
	case <-t.C:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.busy != nil {
		e.late = true
	}
	return e.value, !e.at.IsZero(), e.err
}

func (l *loader[T]) read(e *entry[T], load func(context.Context) (T, error)) {
	value, err := load(l.ctx)
	l.mu.Lock()
	e.value, e.err, e.at = value, err, time.Now()
	close(e.busy)
	late := e.late
	e.busy, e.late = nil, false
	l.mu.Unlock()
	if late {
		l.onLate()
	}
}

// drop forgets everything after a change. A read that still runs may have
// started before the change, so its result is dropped with the rest.
func (l *loader[T]) drop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = map[string]*entry[T]{}
}

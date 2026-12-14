package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/flint-ide/extensions/kubernetes/internal/awsprof"
	"github.com/flint-ide/extensions/kubernetes/internal/kube"
)

// The panel's state lives in this process: what the user chose (state.json),
// the kubeconfig's contexts, each context's namespaces, the last overview of
// each namespace shown, the AWS profile of an EKS context. kubectl can take
// longer than view/resolve's 5 seconds, so it never runs inside a resolve:
// reads run in the background (one at a time per thing read), the resolve
// answers from what is kept, with a busy banner while nothing is, and every
// read that ends sends view/refresh (protocol.md, "Slow sources").

const (
	// firstWait is how long a resolve waits for a read already running
	// before it answers from what it has (well within the 5 s).
	firstWait = 2500 * time.Millisecond
	// awsEvery: the AWS profile's files are read again at most this often
	// (the page did the same; logins happen outside the panel).
	awsEvery = 30 * time.Second
	// maxOverviews kept: the namespaces shown last.
	maxOverviews = 16
)

type overviewEntry struct {
	ov  *kube.Overview
	err string
}

type awsEntry struct {
	name string
	p    *awsprof.Profile
	at   time.Time
}

// panelState is guarded by ext.mu.
type panelState struct {
	ui       uiState
	uiLoaded bool

	contexts       []kube.Context
	contextsLoaded bool
	contextsErr    string
	kubectlErr     string

	namespaces map[string][]string // by context; an entry once listed (nil: not allowed)
	overviews  map[string]overviewEntry
	ovOrder    []string
	aws        awsEntry
	needsInput map[string]bool   // AWS profiles whose refresh asked for input: Log In instead
	busy       map[string]string // item id → badge while an action runs
	flights    map[string]chan struct{}

	visible bool
	stop    chan struct{} // the refresh timer, while visible
}

func scopeKey(context, namespace string) string { return context + "\n" + namespace }

// state loads the remembered choices once; callers hold e.mu.
func (e *ext) stateLocked() *panelState {
	p := &e.panel
	if !p.uiLoaded {
		p.ui = loadState(e.data)
		p.uiLoaded = true
	}
	if p.namespaces == nil {
		p.namespaces = map[string][]string{}
		p.overviews = map[string]overviewEntry{}
		p.needsInput = map[string]bool{}
		p.busy = map[string]string{}
		p.flights = map[string]chan struct{}{}
	}
	return p
}

// scopeLocked is the shown context and namespace: the chosen context while
// it is in the kubeconfig, else the current one, else the first; its
// remembered namespace, else the context's own, else "default".
func (e *ext) scopeLocked() (kube.Context, string) {
	p := e.stateLocked()
	var c kube.Context
	if i := slices.IndexFunc(p.contexts, func(c kube.Context) bool { return c.Name == p.ui.Context }); i >= 0 {
		c = p.contexts[i]
	} else if i := slices.IndexFunc(p.contexts, func(c kube.Context) bool { return c.Current }); i >= 0 {
		c = p.contexts[i]
	} else if len(p.contexts) > 0 {
		c = p.contexts[0]
	}
	ns := p.ui.Namespaces[c.Name]
	if ns == "" {
		ns = c.Namespace
	}
	if ns == "" {
		ns = "default"
	}
	return c, ns
}

// flight runs fn in the background unless a run with the same key is
// running; the channel closes when that run ends.
func (e *ext) flight(key string, fn func()) chan struct{} {
	e.mu.Lock()
	p := e.stateLocked()
	if ch, ok := p.flights[key]; ok {
		e.mu.Unlock()
		return ch
	}
	ch := make(chan struct{})
	p.flights[key] = ch
	e.mu.Unlock()
	e.background(func() {
		defer func() {
			e.mu.Lock()
			delete(e.panel.flights, key)
			e.mu.Unlock()
			close(ch)
		}()
		fn()
	})
	return ch
}

// background runs fn on its own goroutine; tests wait for all with e.wg.
func (e *ext) background(fn func()) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		fn()
	}()
}

// refreshView makes Flint resolve the panel again.
func (e *ext) refreshView() {
	e.c.notify("view/refresh", map[string]any{"view": panelID})
}

// loadContexts reads the kubeconfig, then what the shown context needs.
func (e *ext) loadContexts() chan struct{} {
	return e.flight("contexts", func() {
		k, err := e.kubectl()
		var contexts []kube.Context
		if err == nil {
			contexts, err = k.Contexts(context.Background())
		}
		e.mu.Lock()
		p := e.stateLocked()
		p.contextsLoaded = p.contextsLoaded || err == nil
		p.contextsErr, p.kubectlErr = "", ""
		switch {
		case errors.Is(err, kube.ErrNoKubectl):
			p.kubectlErr = err.Error()
		case err != nil:
			p.contextsErr = err.Error()
		default:
			p.contexts = contexts
		}
		e.mu.Unlock()
		if err == nil {
			e.loadScope(false)
		}
		e.refreshView()
	})
}

// loadScope reads the shown context's namespaces (once) and the shown
// namespace's overview; force reads the namespaces again too.
func (e *ext) loadScope(force bool) {
	e.mu.Lock()
	c, ns := e.scopeLocked()
	_, listed := e.panel.namespaces[c.Name]
	e.mu.Unlock()
	if c.Name == "" {
		return
	}
	if !listed || force {
		e.loadNamespaces(c.Name)
	}
	e.loadOverview(c.Name, ns)
}

func (e *ext) loadNamespaces(name string) chan struct{} {
	return e.flight("namespaces\n"+name, func() {
		k, err := e.kubectl()
		var list []string
		if err == nil {
			list, err = k.Namespaces(context.Background(), name)
		}
		if err != nil {
			// Listing namespaces may be forbidden: the panel then offers a field.
			log.Printf("namespaces of %s: %v", name, err)
			list = nil
		}
		e.mu.Lock()
		e.stateLocked().namespaces[name] = list
		e.mu.Unlock()
		e.refreshView()
	})
}

// loadOverview reads a namespace and keeps the result; on an error the
// last overview stays, with the error.
func (e *ext) loadOverview(name, namespace string) chan struct{} {
	key := scopeKey(name, namespace)
	return e.flight("overview\n"+key, func() {
		k, err := e.kubectl()
		var ov kube.Overview
		if err == nil {
			ov, err = k.Overview(context.Background(), name, namespace)
		}
		e.mu.Lock()
		p := e.stateLocked()
		entry := p.overviews[key]
		if err != nil {
			entry.err = err.Error()
		} else {
			ov = boundOverview(ov, maxAnswer/2)
			entry = overviewEntry{ov: &ov}
		}
		if _, ok := p.overviews[key]; !ok {
			p.ovOrder = append(p.ovOrder, key)
			if len(p.ovOrder) > maxOverviews {
				delete(p.overviews, p.ovOrder[0])
				p.ovOrder = p.ovOrder[1:]
			}
		}
		p.overviews[key] = entry
		e.mu.Unlock()
		e.refreshView()
	})
}

// awsProfileOf is the EKS context's AWS profile, read again when older than
// awsEvery (or never read for this profile).
func (e *ext) awsProfileOf(c kube.Context) *awsprof.Profile {
	if c.AWSProfile == "" {
		return nil
	}
	e.mu.Lock()
	cached := e.stateLocked().aws
	e.mu.Unlock()
	if cached.name == c.AWSProfile && time.Since(cached.at) < awsEvery {
		return cached.p
	}
	p, err := e.awsProfile(c.AWSProfile)
	if err != nil {
		log.Printf("AWS profile %s: %v", c.AWSProfile, err)
		p = nil
	}
	e.mu.Lock()
	e.stateLocked().aws = awsEntry{name: c.AWSProfile, p: p, at: time.Now()}
	e.mu.Unlock()
	return p
}

// forgetAWS makes the next resolve read the AWS profile again.
func (e *ext) forgetAWS() {
	e.mu.Lock()
	e.stateLocked().aws = awsEntry{}
	e.mu.Unlock()
}

// resolve answers view/resolve for the panel from what is kept; it waits a
// little for reads that are already running when it has nothing to show.
func (e *ext) resolve() (json.RawMessage, error) {
	deadline := time.Now().Add(firstWait)
	e.mu.Lock()
	p := e.stateLocked()
	loaded := p.contextsLoaded || p.contextsErr != "" || p.kubectlErr != ""
	e.mu.Unlock()
	if !loaded {
		wait(e.loadContexts(), deadline)
	}

	e.mu.Lock()
	p = e.stateLocked()
	c, ns := e.scopeLocked()
	key := scopeKey(c.Name, ns)
	_, have := p.overviews[key]
	flight, running := p.flights["overview\n"+key]
	e.mu.Unlock()
	if c.Name != "" && !have {
		if !running {
			e.loadScope(false)
			e.mu.Lock()
			flight = e.panel.flights["overview\n"+key]
			e.mu.Unlock()
		}
		if flight != nil {
			wait(flight, deadline)
		}
	}
	aws := e.awsProfileOf(c)

	e.mu.Lock()
	p = e.stateLocked()
	c, ns = e.scopeLocked()
	key = scopeKey(c.Name, ns)
	entry := p.overviews[key]
	_, loading := p.flights["overview\n"+key]
	s := snapshot{
		contexts: slices.Clone(p.contexts), contextsLoaded: p.contextsLoaded, contextsErr: p.contextsErr, kubectlMissing: p.kubectlErr,
		context: c.Name, namespace: ns, namespaces: slices.Clone(p.namespaces[c.Name]), view: p.ui.View,
		ov: entry.ov, ovErr: entry.err, loading: loading, busy: map[string]string{}, now: time.Now(),
	}
	for k, v := range p.busy {
		s.busy[k] = v
	}
	if aws != nil && aws.Name == c.AWSProfile {
		s.aws = aws
		_, s.awsRefreshing = e.refreshing.Load(aws.Name)
		s.awsNeedsInput = p.needsInput[aws.Name]
	}
	e.mu.Unlock()
	return boundedView(s)
}

func wait(ch chan struct{}, deadline time.Time) {
	t := time.NewTimer(max(0, time.Until(deadline)))
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
	}
}

// setVisible starts the refresh timer while the panel is on screen and stops
// it when it is hidden (view/visible).
func (e *ext) setVisible(visible bool) {
	e.mu.Lock()
	p := e.stateLocked()
	p.visible = visible
	e.mu.Unlock()
	e.restartTimer()
	if visible {
		e.tick()
	}
}

// restartTimer (re)starts the timer with the current interval while the
// panel is visible, and stops it otherwise.
func (e *ext) restartTimer() {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.stateLocked()
	if p.stop != nil {
		close(p.stop)
		p.stop = nil
	}
	if !p.visible {
		return
	}
	stop := make(chan struct{})
	p.stop = stop
	every := time.Duration(e.settings.refreshSeconds()) * time.Second
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				e.tick()
			}
		}
	}()
}

// stopTimer stops the refresh timer (shutdown).
func (e *ext) stopTimer() {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.stateLocked()
	p.visible = false
	if p.stop != nil {
		close(p.stop)
		p.stop = nil
	}
}

// tick reads the shown namespace again; the read's end refreshes the panel.
func (e *ext) tick() {
	e.mu.Lock()
	loaded := e.stateLocked().contextsLoaded
	c, ns := e.scopeLocked()
	e.mu.Unlock()
	if loaded && c.Name != "" {
		e.loadOverview(c.Name, ns)
	}
}

// refreshAll reads everything again: the kubeconfig, the namespaces, the
// shown namespace and the AWS profile (the Refresh button and command).
func (e *ext) refreshAll() {
	e.forgetAWS()
	e.mu.Lock()
	loaded := e.stateLocked().contextsLoaded
	e.mu.Unlock()
	e.loadContexts()
	if loaded {
		e.loadScope(true)
	}
}

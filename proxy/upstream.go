package proxy

import (
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/goichi-dev/goichi/core"
)

// upstream is one pool of targets with its balancer and health checker.
type upstream struct {
	bal     *Balancer
	checker *checker
}

func (p *Proxy) newUpstream(targets []*Target) *upstream {
	bal := NewBalancer(targets, p.cfg.Balancer)
	return &upstream{bal: bal, checker: newChecker(p.cfg.HealthCheck, bal, httpProbe(p.cfg.HealthCheck, p.client))}
}

// SetUpstream adds or replaces the pool Config.Select reaches under name while
// the proxy runs, for upstreams that are registered at run time. Requests
// already on their way finish on the old pool. It panics when there is no target
// or a target's URL is not a plain http or https base URL, so check URLs that
// people enter before passing them on.
func (p *Proxy) SetUpstream(name string, targets ...*Target) {
	if p.cfg.Select == nil {
		panic("proxy: SetUpstream needs Config.Select")
	}
	mustTargets(name, targets)
	next := p.newUpstream(targets)

	p.mu.Lock()
	old := p.named[name]
	p.named[strings.Clone(name)] = next
	if p.running {
		next.checker.start()
	}
	p.mu.Unlock()

	if old != nil {
		old.checker.stop()
	}
}

// RemoveUpstream drops the pool under name. Requests for it are answered 404
// from then on.
func (p *Proxy) RemoveUpstream(name string) {
	p.mu.Lock()
	old := p.named[name]
	delete(p.named, name)
	p.mu.Unlock()

	if old != nil {
		old.checker.stop()
	}
}

// choose returns the pool that serves this request, or nil when Select names
// one that does not exist.
func (p *Proxy) choose(c *core.Context) *upstream {
	if p.cfg.Select == nil {
		return p.single
	}
	name := p.cfg.Select(c)
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.named[name]
}

func (p *Proxy) upstreams() []*upstream {
	if p.single != nil {
		return []*upstream{p.single}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	all := make([]*upstream, 0, len(p.named))
	for _, name := range slices.Sorted(maps.Keys(p.named)) {
		all = append(all, p.named[name])
	}
	return all
}

func mustTargets(name string, targets []*Target) {
	if len(targets) == 0 {
		panic("proxy: upstream " + name + " has no targets")
	}
	for _, t := range targets {
		if t == nil {
			panic("proxy: upstream " + name + " has a nil target")
		}
		t.URL = normalizeURL(t.URL)
		u, err := url.Parse(t.URL)
		if err != nil || u.Hostname() == "" || u.User != nil ||
			strings.ContainsAny(t.URL, "?#") || strings.Count(t.URL, "://") > 1 {
			panic("proxy: upstream " + name + " has a target that is not an http or https base URL")
		}
	}
}

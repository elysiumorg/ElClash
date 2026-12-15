package outboundgroup

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/metacubex/mihomo/adapter/provider"
	"github.com/metacubex/mihomo/common/contextutils"
	"github.com/metacubex/mihomo/component/pingconfig"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/log"

	"golang.org/x/sync/errgroup"
)

var errNoServiceCandidate = errors.New("no confirmed service health check candidate")

type serviceProbeOwner struct{}

var serviceWorkers = make(chan struct{}, 4)

type serviceChecks struct {
	scheduler *provider.HealthCheck
	probe     pingconfig.ServiceProbe
	fallback  bool
	round     chan struct{}
	start     sync.Once

	mu      sync.Mutex
	results map[C.Proxy]*serviceCandidate
	current C.Proxy
}

type serviceCandidate struct {
	route   serviceRoute
	samples []pingconfig.ServiceResult
}

func (u *URLTest) setService(profile *pingconfig.Profile, lazy, fallback bool) {
	u.GroupBase.allowEmpty = true
	u.service = &serviceChecks{
		probe: profile.Service.Probe, fallback: fallback, round: make(chan struct{}, 1),
		results: map[C.Proxy]*serviceCandidate{},
	}
	u.service.scheduler = provider.NewGroupHealthCheck(profile.Interval, lazy, func(ctx context.Context) {
		_, _ = u.runServiceChecks(ctx, true)
	})
}

func (u *URLTest) HasServiceCheck() bool { return u.service != nil }

func (u *URLTest) StartServiceChecks() {
	if u.service != nil {
		u.service.start.Do(u.service.scheduler.Start)
	}
}

func (u *URLTest) StopServiceChecks() {
	if u.service != nil {
		u.service.scheduler.Stop()
	}
}

type serviceRoute struct {
	C.Proxy
	udpDisabled bool
}

func (r serviceRoute) SupportUDP() bool {
	return !r.udpDisabled && r.Proxy.SupportUDP()
}

func (r serviceRoute) ListenPacketContext(ctx context.Context, metadata *C.Metadata) (C.PacketConn, error) {
	if !r.SupportUDP() {
		return nil, C.ErrNotSupport
	}
	return r.Proxy.ListenPacketContext(ctx, metadata)
}

// Pin one route for all the requests of a probe. Destination-dependent
// groups cannot promise that the player and CDN sockets share a leaf.
func (u *URLTest) serviceLeaf(p C.Proxy, touch bool) serviceRoute {
	seen := map[C.ProxyAdapter]struct{}{u: {}}
	route := serviceRoute{udpDisabled: u.disableUDP}
	for p != nil {
		a := p.Adapter()
		if _, ok := seen[a]; ok {
			return serviceRoute{}
		}
		switch g := a.(type) {
		case *Selector:
			route.udpDisabled = route.udpDisabled || g.disableUDP
		case *Fallback:
			route.udpDisabled = route.udpDisabled || g.disableUDP
		case *URLTest:
			route.udpDisabled = route.udpDisabled || g.disableUDP
		case ProxyGroup:
			return serviceRoute{}
		default:
			if p.Type() == C.Compatible || p.ProxyInfo().DialerProxy != "" {
				return serviceRoute{}
			}
			route.Proxy = p
			return route
		}
		seen[a] = struct{}{}
		next := a.Unwrap(&C.Metadata{}, touch)
		if g, ok := a.(interface{ EmptyFallback() C.Proxy }); ok && next == g.EmptyFallback() {
			return serviceRoute{}
		}
		if r, ok := next.(serviceRoute); ok {
			route.udpDisabled = route.udpDisabled || r.udpDisabled
			next = r.Proxy
		}
		p = next
	}
	return serviceRoute{}
}

func (u *URLTest) runServiceChecks(parent context.Context, background bool) (map[string]uint16, error) {
	s := u.service
	if err := s.scheduler.Context().Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	stop := contextutils.AfterFunc(s.scheduler.Context(), cancel)
	defer stop()
	defer cancel()

	if background {
		select {
		case s.round <- struct{}{}:
		default:
			return nil, nil
		}
	} else {
		select {
		case s.round <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	defer func() { <-s.round }()

	candidates := u.GetProxies(false)
	out := make(map[string]uint16)
	active := make(map[C.Proxy]struct{}, len(candidates))
	var workers errgroup.Group
	workers.SetLimit(cap(serviceWorkers))
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			break
		}
		if _, duplicate := active[candidate]; duplicate {
			continue
		}
		active[candidate] = struct{}{}
		candidate := candidate
		workers.Go(func() error {
			route := u.serviceLeaf(candidate, false)
			result := pingconfig.ServiceResult{Status: pingconfig.Inconclusive, Reason: "unavailable_or_unpinnable_route"}
			if route.Proxy != nil {
				select {
				case serviceWorkers <- struct{}{}:
				case <-ctx.Done():
					return nil
				}
				defer func() { <-serviceWorkers }()
				probeCtx, done := context.WithTimeout(C.WithHealthCheck(context.WithValue(ctx, serviceProbeOwner{}, u)), u.PingProfile().Timeout)
				result = s.probe(probeCtx, route)
				done()
			}
			if ctx.Err() != nil {
				return nil
			}
			result.Time = time.Now()
			s.mu.Lock()
			defer s.mu.Unlock()
			entry := s.results[candidate]
			if entry == nil || entry.route != route {
				entry = &serviceCandidate{route: route}
				s.results[candidate] = entry
			}
			if len(entry.samples) == u.PingProfile().Sampling {
				copy(entry.samples, entry.samples[1:])
				entry.samples = entry.samples[:len(entry.samples)-1]
			}
			entry.samples = append(entry.samples, result)
			if result.Status == pingconfig.Healthy {
				out[candidate.Name()] = result.Delay
			}
			return nil
		})
	}
	_ = workers.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	for p := range s.results {
		if _, ok := active[p]; !ok {
			delete(s.results, p)
		}
	}
	s.mu.Unlock()
	u.serviceProxy(false)
	if len(out) == 0 {
		return out, errNoServiceCandidate
	}
	return out, nil
}

func (e *serviceCandidate) score(now time.Time, window time.Duration) float64 {
	var score, n float64
	for _, sample := range e.samples {
		if sample.Status == pingconfig.Healthy && now.Sub(sample.Time) <= window {
			score += sample.Score
			n++
		}
	}
	if n == 0 {
		last := e.samples[len(e.samples)-1]
		return last.Score
	}
	return score / n
}

func (u *URLTest) serviceProxy(touch bool) C.Proxy {
	if touch {
		u.service.scheduler.Touch()
	}
	proxies := u.GetProxies(touch)
	_, selected := u.selectServiceProxy(proxies, touch)
	if selected.Proxy == nil && u.service.fallback {
		return u.EmptyFallback()
	}
	if selected.Proxy == nil {
		return nil
	}
	return selected
}

func (u *URLTest) selectServiceProxy(proxies []C.Proxy, touch bool) (C.Proxy, serviceRoute) {
	routes := make(map[C.Proxy]serviceRoute, len(proxies))
	for _, p := range proxies {
		routes[p] = u.serviceLeaf(p, touch)
	}
	s := u.service
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	var best C.Proxy
	bestScore := math.Inf(1)
	currentScore := math.Inf(1)
	for _, p := range proxies {
		e := s.results[p]
		if e == nil || e.route != routes[p] || e.samples[len(e.samples)-1].Status != pingconfig.Healthy {
			continue
		}
		if p.Name() == u.selected.Load() {
			best, bestScore = p, 0
			break
		}
		score := e.score(now, u.PingProfile().Window())
		if score < bestScore {
			best, bestScore = p, score
		}
		if p == s.current {
			currentScore = score
		}
	}
	if best != nil && bestScore > 0 && currentScore <= bestScore+float64(u.tolerance) {
		best = s.current
	}
	if s.current != best {
		if best == nil {
			log.Debugln("[URLTest] group=%q reason=no_confirmed_candidate", u.Name())
		} else {
			log.Debugln("[URLTest] group=%q selected=%q outbound=%q reason=%s", u.Name(), best.Name(), routes[best].Name(), u.PingProfile().Service.YouTube.Selection)
		}
		s.current = best
	}
	return best, routes[best]
}

// ServiceDelay is the single-delay API used by clients probing a group as a proxy.
func (u *URLTest) ServiceDelay(ctx context.Context) (uint16, error) {
	delays, err := u.runServiceChecks(ctx, false)
	if err != nil {
		return 0, err
	}
	if p, _ := u.selectServiceProxy(u.GetProxies(false), false); p != nil {
		if delay := delays[p.Name()]; delay != 0 {
			return delay, nil
		}
	}
	return 0, errNoServiceCandidate
}

func (u *URLTest) marshalServiceChecks() ([]byte, error) {
	proxies := u.GetProxies(false)
	current, _ := u.selectServiceProxy(proxies, false)
	routes := make(map[C.Proxy]serviceRoute, len(proxies))
	for _, p := range proxies {
		routes[p] = u.serviceLeaf(p, false)
	}
	all := make([]string, 0, len(proxies))
	results := make(map[string]any, len(proxies))
	history := []C.DelayHistory{}
	s := u.service
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range proxies {
		all = append(all, p.Name())
		e := s.results[p]
		if e == nil || e.route != routes[p] {
			results[p.Name()] = map[string]string{"status": pingconfig.Unknown}
			continue
		}
		results[p.Name()] = e.samples[len(e.samples)-1]
		if p == current {
			for _, sample := range e.samples {
				history = append(history, C.DelayHistory{Time: sample.Time, Delay: sample.Delay})
			}
		}
	}
	now, fallback := "", ""
	if s.fallback {
		fallback = u.EmptyFallback().Name()
		now = fallback
	}
	if current != nil {
		now = current.Name()
	}
	return json.Marshal(map[string]any{
		"type": u.Type().String(), "now": now, "all": all, "testUrl": u.testUrl,
		"expectedStatus": u.expectedStatus, "fixed": u.selected.Load(), "hidden": u.Hidden(), "icon": u.Icon(),
		"emptyFallback": fallback, "alive": current != nil, "history": history,
		"pingConfig": u.PingProfile(), "serviceHealth": results,
	})
}

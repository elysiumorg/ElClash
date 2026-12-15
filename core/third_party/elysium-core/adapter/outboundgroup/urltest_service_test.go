package outboundgroup

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/adapter/outbound"
	"github.com/metacubex/mihomo/component/pingconfig"
	C "github.com/metacubex/mihomo/constant"
	P "github.com/metacubex/mihomo/constant/provider"
)

func serviceGroupForTest(t *testing.T, name string, proxyMap map[string]C.Proxy, providers map[string]P.ProxyProvider, proxies, use []string, fallback string, probe pingconfig.ServiceProbe) *URLTest {
	t.Helper()
	raw := map[string]any{
		"name": name, "type": "url-test", "proxies": proxies, "use": use, "empty-fallback": fallback,
		"url": "https://example.test/generate_204", "tolerance": 30,
		"ping-config": map[string]any{"type": "youtube", "sampling": 2, "youtube": map[string]any{"video-id": "aqz-KE-bpKQ"}},
	}
	group, err := ParseProxyGroup(raw, proxyMap, providers, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := group.(*URLTest)
	u.service.probe = probe
	t.Cleanup(u.StopServiceChecks)
	return u
}

func serviceProxiesForTest() map[string]C.Proxy {
	proxies := map[string]C.Proxy{
		"COMPATIBLE": adapter.NewProxy(outbound.NewCompatible()),
		"REJECT":     adapter.NewProxy(outbound.NewReject()),
	}
	for _, name := range []string{"first", "second"} {
		proxies[name] = adapter.NewProxy(outbound.NewDirectWithOption(outbound.DirectOption{Name: name}))
	}
	return proxies
}

func TestServiceURLTestIsolationAndFallback(t *testing.T) {
	proxies := serviceProxiesForTest()
	providers := make(map[string]P.ProxyProvider)
	probe := func(_ context.Context, p C.Proxy) pingconfig.ServiceResult {
		if p.Name() == "first" {
			return pingconfig.ServiceResult{Status: pingconfig.Unhealthy}
		}
		return pingconfig.ServiceResult{Status: pingconfig.Healthy, Delay: 31, Score: 31}
	}
	u := serviceGroupForTest(t, "youtube", proxies, providers, []string{"first", "second"}, nil, "", probe)
	other := serviceGroupForTest(t, "other", proxies, providers, []string{"first", "second"}, nil, "REJECT",
		func(context.Context, C.Proxy) pingconfig.ServiceResult {
			return pingconfig.ServiceResult{Status: pingconfig.Inconclusive}
		})
	if u.Now() != "" || !proxies["first"].AliveForTestUrl(u.testUrl) {
		t.Fatal("specialized state followed HTTP alive")
	}
	serialized := func(group *URLTest) map[string]json.RawMessage {
		t.Helper()
		b, err := adapter.NewProxy(group).MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal(b, &parsed); err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	var initial map[string]struct{ Status string }
	api := serialized(u)
	if err := json.Unmarshal(api["serviceHealth"], &initial); err != nil || initial["first"].Status != pingconfig.Unknown || string(api["alive"]) != "false" {
		t.Fatalf("initial data=%s err=%v", api["serviceHealth"], err)
	}
	if u.Unwrap(&C.Metadata{}, false) != nil {
		t.Fatal("unexpected implicit fallback")
	}
	if other.Now() != "REJECT" || string(serialized(other)["alive"]) != "false" {
		t.Fatal("explicit fallback marked healthy")
	}
	delays, err := u.URLTest(context.Background(), "https://unrelated.test", nil)
	if err != nil || len(delays) != 1 || delays["second"] != 31 || u.Now() != "second" {
		t.Fatalf("delays=%v now=%s err=%v", delays, u.Now(), err)
	}
	if !proxies["first"].AliveForTestUrl(u.testUrl) || other.Now() != "REJECT" {
		t.Fatal("another result changed HTTP or a second group's selection")
	}
	if string(serialized(u)["alive"]) != "true" {
		t.Fatal("group API did not report confirmed candidate")
	}
	if _, err := other.URLTest(context.Background(), "", nil); !errors.Is(err, errNoServiceCandidate) {
		t.Fatalf("no healthy candidates: %v", err)
	}
}

func TestServiceURLTestNestedRouteAndProvider(t *testing.T) {
	proxies := serviceProxiesForTest()
	providers := make(map[string]P.ProxyProvider)
	nested, err := ParseProxyGroup(map[string]any{
		"name": "nested", "type": "select", "proxies": []string{"first", "second"},
	}, proxies, providers, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	proxies["nested"] = adapter.NewProxy(nested)
	probe := func(_ context.Context, p C.Proxy) pingconfig.ServiceResult {
		if p.Name() != "first" {
			return pingconfig.ServiceResult{Status: pingconfig.Unhealthy}
		}
		return pingconfig.ServiceResult{Status: pingconfig.Healthy, Delay: 14, Score: 14}
	}
	u := serviceGroupForTest(t, "youtube", proxies, providers, []string{"nested"}, nil, "", probe)
	delays, err := u.URLTest(context.Background(), "", nil)
	if err != nil || delays["nested"] != 14 || u.Now() != "nested" || u.Unwrap(&C.Metadata{}, false).Name() != "first" {
		t.Fatalf("delays=%v now=%s err=%v", delays, u.Now(), err)
	}
	nested.(SelectAble).ForceSet("second")
	if u.Now() != "" || u.Unwrap(&C.Metadata{}, false) != nil {
		t.Fatal("old leaf result authorized a new route")
	}

	using := serviceGroupForTest(t, "from-provider", proxies, providers, nil, []string{"nested"}, "", probe)
	if delay, err := using.ServiceDelay(context.Background()); err != nil || delay != 14 || using.Now() != "first" {
		t.Fatalf("provider result: now=%s delay=%d err=%v", using.Now(), delay, err)
	}
}

func TestServiceURLTestToleranceAndLatestFailure(t *testing.T) {
	proxies := serviceProxiesForTest()
	providers := make(map[string]P.ProxyProvider)
	// Scores are immutable for each completed round.
	results := map[string]pingconfig.ServiceResult{
		"first":  {Status: pingconfig.Healthy, Delay: 70, Score: 70},
		"second": {Status: pingconfig.Healthy, Delay: 90, Score: 90},
	}
	u := serviceGroupForTest(t, "scores", proxies, providers, []string{"first", "second"}, nil, "",
		func(_ context.Context, p C.Proxy) pingconfig.ServiceResult { return results[p.Name()] })
	run := func(want string) {
		t.Helper()
		if _, err := u.URLTest(context.Background(), "", nil); err != nil || u.Now() != want {
			t.Fatalf("now=%q want=%q err=%v", u.Now(), want, err)
		}
	}
	run("first") // lower score wins
	results["second"] = pingconfig.ServiceResult{Status: pingconfig.Healthy, Delay: 60, Score: 60}
	run("first")
	run("first") // within tolerance
	results["first"] = pingconfig.ServiceResult{Status: pingconfig.Unhealthy}
	run("second") // the older healthy sample cannot hide the latest failure
}

func TestServiceURLTestStopsActiveRun(t *testing.T) {
	proxies := serviceProxiesForTest()
	providers := make(map[string]P.ProxyProvider)
	started := make(chan struct{})
	stopped := make(chan struct{})
	u := serviceGroupForTest(t, "stop", proxies, providers, []string{"first"}, nil, "", func(ctx context.Context, _ C.Proxy) pingconfig.ServiceResult {
		close(started)
		<-ctx.Done()
		close(stopped)
		return pingconfig.ServiceResult{Status: pingconfig.Unhealthy}
	})
	u.StartServiceChecks() // starts immediately even while lazy and untouched
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("initial probe did not start")
	}
	u.StopServiceChecks()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("probe survived cancellation")
	}
	if _, err := u.URLTest(context.Background(), "", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a retired group accepted a new probe: %v", err)
	}
}

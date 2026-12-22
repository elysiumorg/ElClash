package tunnel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	N "github.com/metacubex/mihomo/common/net"

	C "github.com/metacubex/mihomo/constant"
)

type auditOutbound struct {
	C.Proxy
	tp C.AdapterType
}

func (p *auditOutbound) Type() C.AdapterType            { return p.tp }
func (*auditOutbound) SupportUDP() bool                 { return true }
func (*auditOutbound) Unwrap(*C.Metadata, bool) C.Proxy { return nil }

type auditRule struct {
	C.Rule
	host, outbound string
}

func (*auditRule) RuleType() C.RuleType { return C.Domain }
func (r *auditRule) Payload() string    { return r.host }
func (r *auditRule) Match(metadata *C.Metadata, _ C.RuleMatchHelper) (bool, string) {
	return metadata.Host == r.host, r.outbound
}

func TestZapret2RoutingReload(t *testing.T) {
	oldProxies, oldProviders, oldRules, oldSubRules, oldRuleProviders := proxies, providers, rules, subRules, ruleProviders
	oldUDP := udpRoute.Load()
	t.Cleanup(func() {
		UpdateRouting(oldProxies, oldProviders, oldRules, oldSubRules, oldRuleProviders)
		udpRoute.Store(oldUDP)
	})

	direct := &auditOutbound{tp: C.Direct}
	zapret2 := &auditOutbound{tp: C.Zapret2}
	freedom := &auditOutbound{tp: C.Freedom}
	withV2 := map[string]C.Proxy{"DIRECT": direct, "ZAPRET2": zapret2}
	withV1 := map[string]C.Proxy{"DIRECT": direct, "V1": freedom}
	ruleV2 := []C.Rule{&auditRule{host: "selected.example", outbound: "ZAPRET2"}}
	ruleV1 := []C.Rule{&auditRule{host: "selected.example", outbound: "V1"}}

	UpdateRouting(withV2, nil, ruleV2, nil, nil)
	if got, _, err := resolveMetadata(&C.Metadata{NetWork: C.UDP, Host: "direct.example"}); err != nil || got != direct {
		t.Fatalf("non-matching traffic did not select DIRECT: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			UpdateRouting(withV1, nil, ruleV1, nil, nil)
			UpdateRouting(withV2, nil, ruleV2, nil, nil)
		}
	}()
	defer wg.Wait()
	for i := 0; i < 100; i++ {
		got, _, err := resolveMetadata(&C.Metadata{NetWork: C.UDP, Host: "selected.example"})
		if errors.Is(err, errRoutingChanged) {
			continue
		}
		if err != nil || (got != zapret2 && got != freedom) {
			t.Fatalf("mixed rules and proxies during reload: %v", err)
		}
	}
}

func TestZapret2UDPSessionKeys(t *testing.T) {
	const source = "192.0.2.10:50000"
	direct := C.Metadata{NetWork: C.UDP, Host: "direct.example", DstPort: 443}
	selected := C.Metadata{NetWork: C.UDP, Host: "selected.example", DstPort: 443}
	active := &udpRouting{generation: 1, split: true}
	reloaded := &udpRouting{generation: 2, split: true}
	key := udpSessionKey(source, &selected, active)
	if key == udpSessionKey(source, &direct, active) || key == udpSessionKey(source, &selected, reloaded) {
		t.Fatal("destination or configuration generation reused the UDP socket")
	}
	if udpSessionKey(source, &direct, nil) != source {
		t.Fatal("legacy UDP session key changed")
	}
	afterRemoval := &udpRouting{generation: 3}
	if removed := udpSessionKey(source, &direct, afterRemoval); removed == source || removed == key ||
		removed != udpSessionKey(source, &selected, afterRemoval) {
		t.Fatal("removing Zapret2 must start fresh, destination-independent sessions")
	}
	selected.InUser = "another-user"
	if udpSessionKey(source, &selected, active) == key {
		t.Fatal("different inbound users must not reuse a policy-dependent UDP session")
	}
}

func TestDirectUDPReusesSocketWithZapret2Configured(t *testing.T) {
	oldProxies, oldProviders, oldRules, oldSubRules, oldRuleProviders := proxies, providers, rules, subRules, ruleProviders
	oldMode, oldStatus, oldUDP := Mode(), Status(), udpRoute.Load()
	t.Cleanup(func() {
		SetMode(oldMode)
		status.Store(oldStatus)
		UpdateRouting(oldProxies, oldProviders, oldRules, oldSubRules, oldRuleProviders)
		udpRoute.Store(oldUDP)
	})

	direct := &udpTestProxy{t: t, auditOutbound: auditOutbound{tp: C.Direct}, name: "DIRECT"}
	zapret := &udpTestProxy{t: t, auditOutbound: auditOutbound{tp: C.Zapret2}, name: "zapret"}
	group := &udpTestProxy{auditOutbound: auditOutbound{tp: C.Selector}, name: "select", selected: direct}
	UpdateRouting(map[string]C.Proxy{"DIRECT": direct, "zapret": zapret, "select": group}, nil, []C.Rule{
		&auditRule{host: "group.example", outbound: "select"},
		&auditRule{host: "zapret.example", outbound: "zapret"},
	}, nil, nil)
	SetMode(Rule)
	OnRunning()

	inbound := t.TempDir()
	first := sendUDPTestPacket(t, inbound, "")
	second := sendUDPTestPacket(t, inbound, "group.example")
	third := sendUDPTestPacket(t, inbound, "zapret.example")
	fourth := sendUDPTestPacket(t, inbound, "zapret.example")
	if first != second || first == third || first == fourth || third == fourth {
		t.Fatalf("direct=%v, selector=%v, zapret=%v/%v: DIRECT must share a socket and Zapret2 must stay separate", first, second, third, fourth)
	}
}

func sendUDPTestPacket(t *testing.T, inbound, host string) netip.AddrPort {
	t.Helper()
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	destination := listener.LocalAddr().(*net.UDPAddr).AddrPort()
	source := netip.MustParseAddrPort("198.18.0.1:55395")
	packet := &udpTestPacket{source: source}
	adapter := C.NewPacketAdapter(packet, &C.Metadata{
		Type: C.TUN, NetWork: C.UDP, SrcIP: source.Addr(), SrcPort: source.Port(),
		DstIP: destination.Addr(), DstPort: destination.Port(), Host: host, InName: inbound,
	})
	handleUDPConn(adapter)
	_ = listener.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, addr, err := listener.ReadFromUDPAddrPort(make([]byte, 1))
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

type udpTestPacket struct{ source netip.AddrPort }

func (*udpTestPacket) Data() []byte                                   { return []byte{1} }
func (*udpTestPacket) Drop()                                          {}
func (p *udpTestPacket) LocalAddr() net.Addr                          { return net.UDPAddrFromAddrPort(p.source) }
func (*udpTestPacket) WriteBack(data []byte, _ net.Addr) (int, error) { return len(data), nil }

type udpTestProxy struct {
	auditOutbound
	name     string
	selected C.Proxy
	t        *testing.T
}

func (p *udpTestProxy) Name() string                                { return p.name }
func (p *udpTestProxy) Adapter() C.ProxyAdapter                     { return p }
func (p *udpTestProxy) Unwrap(*C.Metadata, bool) C.Proxy            { return p.selected }
func (*udpTestProxy) ResolveUDP(context.Context, *C.Metadata) error { return nil }

func (p *udpTestProxy) ListenPacketContext(context.Context, *C.Metadata) (C.PacketConn, error) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p.t.Cleanup(func() { _ = pc.Close() })
	return &udpTestConn{EnhancePacketConn: N.NewEnhancePacketConn(pc), chain: C.Chain{p.Name()}}, nil
}

type udpTestConn struct {
	N.EnhancePacketConn
	chain C.Chain
}

func (c *udpTestConn) Chains() C.Chain                             { return c.chain }
func (*udpTestConn) ProviderChains() C.Chain                       { return nil }
func (*udpTestConn) RemoteDestination() string                     { return "" }
func (*udpTestConn) ResolveUDP(context.Context, *C.Metadata) error { return nil }
func (c *udpTestConn) AppendToChains(a C.ProxyAdapter)             { c.chain = append(c.chain, a.Name()) }

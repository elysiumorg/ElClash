package tunnel

import (
	"context"
	"fmt"
	"time"

	C "github.com/metacubex/mihomo/constant"
)

// Only selectors can be pinned to their current leaf without skipping a
// per-destination policy or a proxy group's dialing behavior.
func udpDirectProxy(proxy C.Proxy, metadata *C.Metadata) (C.Proxy, []C.Proxy) {
	var selectors []C.Proxy
	for proxy != nil && proxy.Type() == C.Selector {
		selectors = append(selectors, proxy)
		proxy = proxy.Unwrap(metadata, true)
	}
	if proxy == nil || proxy.Type() != C.Direct || proxy.Name() != "DIRECT" {
		return nil, nil
	}
	return proxy, selectors
}

func forwardDirectUDP(packet C.PacketAdapter, ingressKey string, sender C.PacketSender, queue *packetSender, metadata *C.Metadata, rule C.Rule, routing *udpRouting, direct C.Proxy, selectors []C.Proxy) {
	defer func() {
		sender.Close()
		natTable.Delete(ingressKey)
	}()

	// Each destination still gets its own sniffing and routing decision. Only
	// those that selected the built-in DIRECT may share the outbound socket.
	target := metadata.Pure().Clone()
	resolver, ok := direct.Adapter().(interface {
		ResolveUDP(context.Context, *C.Metadata) error
	})
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), C.DefaultUDPTimeout)
	err := resolver.ResolveUDP(ctx, target)
	cancel()
	if err != nil {
		logMetadataErr(metadata, rule, direct, err)
		return
	}
	if routing != udpRoute.Load() {
		return
	}

	origin := packet.Metadata()
	key := fmt.Sprintf("direct/%d/%q/%d/%q/%q/%q/%q", routing.generation, packet.Key(),
		origin.Type, origin.InName, origin.InUser, origin.SpecialProxy, origin.SpecialRules)
	entry, loaded := natTable.GetOrCreate(key, func() C.PacketSender { return newPacketSender() })
	shared := entry.(*packetSender)
	shared.AddMapping(origin, target)
	if !loaded {
		target.Host = "" // Already resolved using the DIRECT outbound.
		go func() {
			if !runUDPSession(packet, key, shared, metadata, target, rule, direct, selectors) {
				shared.Close()
				natTable.Delete(key)
			}
		}()
	}

	idle := time.NewTimer(udpTimeout)
	defer idle.Stop()
	for {
		select {
		case <-idle.C:
			return
		case <-shared.ctx.Done():
			return
		case next := <-queue.ch:
			shared.Send(next)
			idle.Reset(udpTimeout)
		}
	}
}

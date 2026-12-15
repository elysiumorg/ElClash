package pingconfig

import (
	"context"
	"errors"
	"net"
	"syscall"

	C "github.com/metacubex/mihomo/constant"
)

func dialServiceTCP(ctx context.Context, p C.Proxy, addr string) (net.Conn, error) {
	metadata := C.Metadata{Type: C.INNER, NetWork: C.TCP}
	if err := metadata.SetRemoteAddress(addr); err != nil {
		return nil, err
	}
	return p.DialContext(ctx, &metadata)
}

func listenServiceUDP(ctx context.Context, p C.Proxy, addr string) (C.PacketConn, *net.UDPAddr, error) {
	metadata := C.Metadata{Type: C.INNER, NetWork: C.UDP}
	if err := metadata.SetRemoteAddress(addr); err != nil {
		return nil, nil, err
	}
	pc, err := p.ListenPacketContext(ctx, &metadata)
	if err != nil {
		return nil, nil, err
	}
	if !metadata.Resolved() {
		if err := pc.ResolveUDP(ctx, &metadata); err != nil {
			_ = pc.Close()
			return nil, nil, err
		}
	}
	remote := metadata.UDPAddr()
	if remote == nil {
		_ = pc.Close()
		return nil, nil, errors.New("unresolved UDP remote")
	}
	return pc, remote, nil
}

func networkReason(err error, fallback string) string {
	var dns *net.DNSError
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dns):
		return "dns_failure"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	default:
		return fallback
	}
}

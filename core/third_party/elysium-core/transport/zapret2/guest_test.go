package zapret2

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestExampleProfilesInitialize(t *testing.T) {
	data, err := os.ReadFile("../../docs/zapret2.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Proxies []struct {
			Options []string `yaml:"options"`
		} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Proxies) != 1 {
		t.Fatalf("expected one example proxy, got %d", len(config.Proxies))
	}
	args, err := strategyArgs(config.Proxies[0].Options)
	if err != nil {
		t.Fatal(err)
	}
	g, err := newGuest(args, "")
	if err != nil {
		t.Fatal(err)
	}
	g.close()
}

func TestImportedStrategiesInitialize(t *testing.T) {
	data, err := os.ReadFile("../../docs/zapret2-strategies.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Proxies []struct {
			Name    string   `yaml:"name"`
			Options []string `yaml:"options"`
		}
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Proxies) != 18 {
		t.Fatalf("expected 18 imported strategies, got %d", len(config.Proxies))
	}
	for _, proxy := range config.Proxies {
		t.Run(proxy.Name, func(t *testing.T) {
			args, err := strategyArgs(proxy.Options)
			if err != nil {
				t.Fatal(err)
			}
			g, err := newGuest(args, "")
			if err != nil {
				t.Fatal(err)
			}
			defer g.close()
			serverName := "rr.example.googlevideo.com"
			port := uint16(443)
			discord := strings.HasPrefix(proxy.Name, "DC-")
			game := strings.HasPrefix(proxy.Name, "GAME-")
			if discord {
				serverName, port = "example.discord.media", 8443
			} else if game {
				serverName, port = "game.example", 27015
			}
			packet := tlsHelloPacket(t, serverName, port)
			flow := socketFlow{local: netip.MustParseAddrPort("192.0.2.10:50000"),
				remote: netip.AddrPortFrom(netip.MustParseAddr("198.51.100.10"), port), tcp: true}
			result, err := g.process(packet, true, func(p []byte) bool { return flow.matchesPacket(p, true) })
			if err != nil || len(result.packets) == 0 {
				t.Fatalf("%s TLS: emitted=%d, err=%v", serverName, len(result.packets), err)
			}
			if discord || game {
				udpPort := uint16(55000)
				packet := make([]byte, 28+74)
				copy(packet, []byte{0x45, 0, 0, 0, 0, 0, 0, 0, 64, 17, 0, 0,
					192, 0, 2, 10, 198, 51, 100, 10, 0xc3, 0x50, 0, 0, 0, 0, 0, 0})
				if game {
					udpPort = 27015
					packet = packet[:32]
					copy(packet[28:], []byte{0x12, 0x34, 0x56, 0x78})
				} else {
					binary.BigEndian.PutUint32(packet[28:32], 0x00010046)
					binary.BigEndian.PutUint32(packet[32:36], 123)
				}
				binary.BigEndian.PutUint16(packet[2:4], uint16(len(packet)))
				binary.BigEndian.PutUint16(packet[22:24], udpPort)
				binary.BigEndian.PutUint16(packet[24:26], uint16(len(packet)-20))
				flow := socketFlow{local: netip.MustParseAddrPort("192.0.2.10:50000"),
					remote: netip.AddrPortFrom(netip.MustParseAddr("198.51.100.10"), udpPort)}
				result, err := g.process(packet, true, func(p []byte) bool { return flow.matchesPacket(p, true) })
				if err != nil || !result.keep || len(result.packets) == 0 {
					t.Fatalf("UDP port %d: kept=%v, emitted=%d, err=%v", udpPort, result.keep, len(result.packets), err)
				}
			}
		})
	}
}

func TestDocumentedTLSProfile(t *testing.T) {
	args, err := strategyArgs([]string{
		"--filter-tcp=443", "--filter-l7=tls", "--payload=tls_client_hello",
		"--lua-desync=fake:blob=fake_default_tls:repeats=6",
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := newGuest(args, "")
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()

	packet := tlsHelloPacket(t, "youtube.com", 443)
	result, err := g.process(packet, true, func(p []byte) bool { return !bytes.Equal(p, packet) })
	if err != nil || !result.keep || len(result.packets) != 6 {
		t.Fatalf("TLS profile: got keep=%v, emitted=%d, err=%v", result.keep, len(result.packets), err)
	}
}

// The Discord media profile from kinlay0's general (ALT14).bat uses these
// upstream options. A built-in TLS blob stands in for its external tls_sferum.
func TestALT14DiscordMediaProfile(t *testing.T) {
	args, err := strategyArgs([]string{
		"--lua-init=tls_sferum = fake_default_tls",
		"--name=discord media",
		"--filter-tcp=2053,2083,2087,2096,8443",
		"--hostlist-domains=discord.media",
		"--payload=tls_client_hello",
		"--lua-desync=fake:blob=tls_sferum:repeats=8:tcp_ts=-600000",
		"--lua-desync=multisplit:pos=2:seqovl=661:seqovl_pattern=tls_sferum",
		"--new",
		"--name=discord voice",
		"--filter-udp=19294-19344,50000-50100",
		"--filter-l7=discord,stun",
		"--payload=discord_ip_discovery,stun",
		"--lua-desync=fake:blob=fake_default_quic:repeats=6",
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := newGuest(args, "")
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	packet := tlsHelloPacket(t, "discord.media", 8443)
	result, err := g.process(packet, true, func([]byte) bool { return true })
	if err != nil || len(result.packets) < 2 {
		t.Fatalf("ALT14 Discord media: emitted=%d, err=%v", len(result.packets), err)
	}
}

func tlsHelloPacket(t *testing.T, serverName string, port uint16) []byte {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	if err := server.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() { _ = tls.Client(client, &tls.Config{ServerName: serverName}).Handshake() }()
	var header [5]byte
	if _, err := io.ReadFull(server, header[:]); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint16(header[3:5]))
	if _, err := io.ReadFull(server, body); err != nil {
		t.Fatal(err)
	}
	packet := []byte{
		0x45, 0, 0, 0, 0, 0, 0, 0, 64, 6, 0, 0, 192, 0, 2, 10, 198, 51, 100, 10,
		0xc3, 0x50, 0, 0, 0, 0, 0, 100, 0, 0, 0, 200, 0x50, 0x18, 0xff, 0xff, 0, 0, 0, 0,
	}
	binary.BigEndian.PutUint16(packet[22:24], port)
	binary.BigEndian.PutUint16(packet[2:4], uint16(len(packet)+len(header)+len(body)))
	packet = append(append(packet, header[:]...), body...)
	return packet
}

func TestGuestLoadsOriginalLuaAndProcessesUDP(t *testing.T) {
	cfg, err := strategyArgs([]string{
		"--blob=sample:0x01020304",
		"--filter-udp=443",
		"--payload=all",
		"--lua-desync=fake:blob=sample:payload=all",
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := newGuest(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()

	flow := socketFlow{local: netip.MustParseAddrPort("192.0.2.10:50000"),
		remote: netip.MustParseAddrPort("198.51.100.10:443")}
	packet := []byte{
		0x45, 0, 0, 32, 0, 0, 0, 0, 64, 17, 0, 0, 192, 0, 2, 10, 198, 51, 100, 10,
		0xc3, 0x50, 0x01, 0xbb, 0, 12, 0, 0, 9, 9, 9, 9,
	}
	result, err := g.process(packet, true, func(output []byte) bool { return flow.matchesPacket(output, true) })
	if err != nil {
		t.Fatal(err)
	}
	if !result.keep || len(result.packets) != 1 || !bytes.HasSuffix(result.packets[0], []byte{1, 2, 3, 4}) {
		t.Fatalf("unexpected result from upstream Lua: %+v", result)
	}
	binary.BigEndian.PutUint16(packet[22:24], 444)
	result, err = g.process(packet, true, func([]byte) bool { return true })
	if err != nil || !result.keep || len(result.packets) != 0 {
		t.Fatalf("non-matching profile: %+v, %v", result, err)
	}
}

func TestGuestReportsLuaConfigurationError(t *testing.T) {
	cfg, err := strategyArgs([]string{
		"--lua-desync=unknown_test_function",
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := newGuest(cfg, "")
	if err == nil {
		g.close()
		t.Fatal("invalid Lua strategy was accepted")
	}
	if !strings.Contains(err.Error(), "unknown_test_function") {
		t.Fatal(err)
	}
}

func TestGuestRunsUpstreamTCPSplit(t *testing.T) {
	cfg, err := strategyArgs([]string{
		"--filter-tcp=443", "--payload=all", "--lua-desync=multisplit:pos=2:payload=all",
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := newGuest(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	packet := []byte{
		0x45, 0, 0, 45, 0, 0, 0, 0, 64, 6, 0, 0, 192, 0, 2, 10, 198, 51, 100, 10,
		0xc3, 0x50, 0x01, 0xbb, 0, 0, 0, 100, 0, 0, 0, 200, 0x50, 0x18, 0xff, 0xff, 0, 0, 0, 0,
		'a', 'b', 'c', 'd', 'e',
	}
	flow := socketFlow{local: netip.MustParseAddrPort("192.0.2.10:50000"),
		remote: netip.MustParseAddrPort("198.51.100.10:443"), tcp: true}
	result, err := g.process(packet, true, func(output []byte) bool { return flow.matchesPacket(output, true) })
	if err != nil {
		t.Fatal(err)
	}
	if result.keep || len(result.packets) != 2 ||
		!bytes.HasSuffix(result.packets[0], []byte("ab")) || !bytes.HasSuffix(result.packets[1], []byte("cde")) {
		t.Fatalf("unexpected TCP split: %+v", result)
	}
}

package pingconfig

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	stdtls "crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/metacubex/mihomo/adapter/outbound"
	"github.com/metacubex/mihomo/component/ca"
	C "github.com/metacubex/mihomo/constant"

	"github.com/metacubex/http"
	"github.com/metacubex/quic-go/http3"
	"github.com/metacubex/tls"
)

const testSample = 256 << 10

func testMediaURL(expires time.Time) string {
	return fmt.Sprintf("https://r1.googlevideo.com/videoplayback?expire=%d&sig=test", expires.Unix())
}

func mp4Sample() []byte {
	b := make([]byte, testSample)
	binary.BigEndian.PutUint32(b[:4], 16)
	copy(b[4:], "ftyp")
	copy(b[8:], "isom")
	copy(b[20:], "mdat") // a zero size extends through the end of the stream
	return b
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReadYouTubeMedia(t *testing.T) {
	for _, tc := range []struct {
		name, reason, contentType, contentRange string
		status, protocol                        int
		body                                    []byte
		minSpeed                                int64
	}{
		{"video prefix", "", "video/mp4", "bytes 0-262143/400000", 206, 2, mp4Sample(), 0},
		{"range ignored", "", "video/mp4", "", 200, 2, append(mp4Sample(), make([]byte, 100)...), 0},
		{"HTML", "invalid_media_type", "text/html", "", 200, 2, []byte("<html>blocked</html>"), 0},
		{"JSON with video MIME", "invalid_media_prefix", "video/mp4", "", 200, 2, bytes.Repeat([]byte{'{'}, testSample), 0},
		{"short media", "short_media_body", "video/mp4", "bytes 0-262143/400000", 206, 2, mp4Sample()[:testSample-1], 0},
		{"nonzero range", "invalid_content_range", "video/mp4", "bytes 1-262144/400000", 206, 2, mp4Sample(), 0},
		{"H1 cannot satisfy H2", "protocol_mismatch", "video/mp4", "", 200, 1, mp4Sample(), 0},
		{"403", "media_http_403", "text/html", "", 403, 2, nil, 0},
		{"429", "media_http_429", "text/html", "", 429, 2, nil, 0},
		{"503", "media_http_503", "text/html", "", 503, 2, nil, 0},
		{"slow", "minimum_speed", "video/mp4", "", 200, 2, mp4Sample(), 1 << 62},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := YouTubeConfig{SampleBytes: testSample, MinSpeed: tc.minSpeed}
			format := mediaFormat{URL: testMediaURL(time.Now().Add(time.Hour)), MimeType: "video/mp4"}
			got := config.readMedia(context.Background(), roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != "GET" || req.Header.Get("Range") != "bytes=0-262143" {
					t.Fatalf("unexpected request %s %s", req.Method, req.Header.Get("Range"))
				}
				headers := make(http.Header)
				headers.Set("Content-Type", tc.contentType)
				if tc.contentRange != "" {
					headers.Set("Content-Range", tc.contentRange)
				}
				return &http.Response{StatusCode: tc.status, ProtoMajor: tc.protocol, Header: headers, Body: io.NopCloser(bytes.NewReader(tc.body))}, nil
			}), "h2", format)
			if got.Reason != tc.reason || (got.Status == Healthy) != (tc.reason == "") {
				t.Fatalf("result = %+v", got)
			}
			if got.Status == Healthy && got.Bytes != testSample {
				t.Fatalf("count = %d", got.Bytes)
			}
		})
	}
}

type blockingMediaBody struct{ ctx context.Context }

func (b blockingMediaBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (blockingMediaBody) Close() error               { return nil }

func TestYouTubeMediaInterruption(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		ctx, stop := context.WithTimeout(context.Background(), 15*time.Millisecond)
		if cancel {
			stop()
		}
		y := YouTubeConfig{SampleBytes: testSample}
		r := y.readMedia(ctx, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, ProtoMajor: 2, Header: http.Header{"Content-Type": {"video/mp4"}}, Body: blockingMediaBody{r.Context()}}, nil
		}), "h2", mediaFormat{URL: testMediaURL(time.Now()), MimeType: "video/mp4"})
		stop()
		if (!cancel && r.Reason != "timeout") || (cancel && r.Reason != "canceled") {
			t.Fatalf("cancel=%t got %+v", cancel, r)
		}
	}
}

func TestYouTubeRefresh(t *testing.T) {
	for _, reason := range []string{"signed_url_expired", "media_http_403", "no_direct_media_url"} {
		t.Run(reason, func(t *testing.T) {
			y := YouTubeConfig{Transport: "h2"}
			var resolutions, downloads int
			got := y.check(context.Background(), func(context.Context) (mediaFormat, string, string) {
				resolutions++
				if reason == "no_direct_media_url" {
					return mediaFormat{}, Inconclusive, reason
				}
				return mediaFormat{URL: testMediaURL(time.Now())}, Healthy, ""
			}, func(context.Context, string, mediaFormat) MediaResult {
				downloads++
				if downloads == 1 {
					r := MediaResult{Status: Inconclusive, Reason: reason}
					if reason == "media_http_403" {
						r.HTTPStatus = 403
					}
					return r
				}
				return MediaResult{Status: Healthy, TotalMS: 13}
			})
			if reason == "no_direct_media_url" {
				if resolutions != 1 || downloads != 0 || got.Status != Inconclusive {
					t.Fatalf("resolves=%d gets=%d result=%+v", resolutions, downloads, got)
				}
			} else if resolutions != 2 || downloads != 2 || got.Status != Healthy || got.Delay != 13 {
				t.Fatalf("resolves=%d gets=%d result=%+v", resolutions, downloads, got)
			}
		})
	}
}

type serviceTestProxy struct {
	C.Proxy
	tcp func(context.Context, *C.Metadata) (C.Conn, error)
	udp func(context.Context, *C.Metadata) (C.PacketConn, error)
}

func (p serviceTestProxy) Name() string     { return "probe-route" }
func (p serviceTestProxy) SupportUDP() bool { return p.udp != nil }

func (p serviceTestProxy) DialContext(ctx context.Context, m *C.Metadata) (C.Conn, error) {
	return p.tcp(ctx, m)
}

func (p serviceTestProxy) ListenPacketContext(ctx context.Context, m *C.Metadata) (C.PacketConn, error) {
	return p.udp(ctx, m)
}

func serviceTestCert(t *testing.T) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	spec := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"www.youtube.com", "r1.googlevideo.com"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, err := x509.CreateCertificate(rand.Reader, spec, spec, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.AddCertificate(string(cert)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ca.ResetCertificate)
	return cert, key
}

func TestYouTubeThroughOutbound(t *testing.T) {
	cert, key := serviceTestCert(t)
	sample := mp4Sample()
	format := mediaFormat{URL: testMediaURL(time.Now().Add(time.Hour)), MimeType: "video/mp4", Height: 360}
	var playerCalls, h2Gets, h3Gets, tcpDial, udpDial atomic.Int64
	server := httptest.NewUnstartedServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path == "/youtubei/v1/player" {
			playerCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"playabilityStatus": map[string]string{"status": "OK"},
				"streamingData":     map[string]any{"formats": []mediaFormat{format}},
			})
			return
		}
		if r.Method != "GET" || r.ProtoMajor != 2 || r.Header.Get("Range") != "bytes=0-262143" {
			w.WriteHeader(500)
			return
		}
		h2Gets.Add(1)
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-262143/400000")
		w.WriteHeader(206)
		_, _ = w.Write(sample)
	}))
	server.EnableHTTP2 = true
	server.TLS = &stdtls.Config{Certificates: []stdtls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}}
	server.StartTLS()
	defer server.Close()

	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	udpRemote := udp.LocalAddr().(*net.UDPAddr).AddrPort()
	h3 := &http3.Server{
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.ProtoMajor != 3 || r.Header.Get("Range") != "bytes=0-262143" {
				w.WriteHeader(500)
				return
			}
			h3Gets.Add(1)
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write(sample)
		}),
	}
	exited := make(chan error, 1)
	go func() { exited <- h3.Serve(udp) }()
	defer func() { _ = h3.Close(); <-exited }()

	base := outbound.NewDirect()
	for _, tc := range []struct {
		name, mode, want string
		tcp, udp         bool
	}{
		{"H2 succeeds, H3 unavailable", "auto", Healthy, true, false},
		{"H2 succeeds, H3 fails", "both", Unhealthy, true, false},
		{"H3 succeeds, H2 fails", "auto", Healthy, false, true},
		{"both required and working", "both", Healthy, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := serviceTestProxy{
				tcp: func(ctx context.Context, m *C.Metadata) (C.Conn, error) {
					tcpDial.Add(1)
					if m.Host == "r1.googlevideo.com" && !tc.tcp {
						return nil, errors.New("synthetic media TCP failure")
					}
					if m.Host != "www.youtube.com" && m.Host != "r1.googlevideo.com" {
						return nil, errors.New("unexpected host")
					}
					conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
					if err != nil {
						return nil, err
					}
					return outbound.NewConn(conn, base), nil
				},
			}
			if tc.udp {
				p.udp = func(_ context.Context, m *C.Metadata) (C.PacketConn, error) {
					udpDial.Add(1)
					if m.Host != "r1.googlevideo.com" || m.NetWork != C.UDP {
						return nil, errors.New("unexpected UDP host")
					}
					conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
					if err != nil {
						return nil, err
					}
					m.DstIP, m.DstPort = udpRemote.Addr(), udpRemote.Port()
					return outbound.NewPacketConn(conn, base), nil
				}
			}
			y := YouTubeConfig{VideoID: "aqz-KE-bpKQ", Transport: tc.mode, SampleBytes: testSample}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result := y.probe(ctx, p)
			if result.Status != tc.want || len(result.YouTube) != 2 ||
				(result.YouTube[0].Status == Healthy) != tc.tcp || (result.YouTube[1].Status == Healthy) != tc.udp {
				t.Fatalf("result = %+v", result)
			}
		})
	}
	if playerCalls.Load() != 4 || h2Gets.Load() != 3 || h3Gets.Load() != 2 || tcpDial.Load() != 8 || udpDial.Load() != 2 {
		t.Fatalf("player=%d h2=%d h3=%d tcp=%d udp=%d", playerCalls.Load(), h2Gets.Load(), h3Gets.Load(), tcpDial.Load(), udpDial.Load())
	}
}

func TestYouTubeRejectsForeignAndExpiredURLs(t *testing.T) {
	y := YouTubeConfig{SampleBytes: testSample}
	for _, raw := range []string{
		strings.Replace(testMediaURL(time.Now()), "r1.googlevideo.com", "r1.googlevideo.com.evil.test", 1),
		strings.Replace(testMediaURL(time.Now()), "https://", "http://", 1),
	} {
		if _, ok := mediaURL(raw); ok {
			t.Fatal("accepted foreign or non-TLS URL")
		}
	}
	r := y.fetchMedia(context.Background(), nil, "h2", mediaFormat{URL: testMediaURL(time.Now().Add(-time.Hour))})
	if r.Reason != "signed_url_expired" {
		t.Fatalf("result = %+v", r)
	}
}

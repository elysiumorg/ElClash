package pingconfig

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/metacubex/mihomo/common/contextutils"
	"github.com/metacubex/mihomo/component/ca"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/log"

	"github.com/metacubex/http"
	"github.com/metacubex/http/httptrace"
	"github.com/metacubex/quic-go"
	"github.com/metacubex/quic-go/http3"
	"github.com/metacubex/tls"
)

const youtubePlayer = "https://www.youtube.com/youtubei/v1/player?prettyPrint=false"
const youtubeUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15"

type mediaFormat struct {
	URL           string
	MimeType      string
	Height        int
	ContentLength string
}

type playerResponse struct {
	PlayabilityStatus struct{ Status string }
	StreamingData     struct {
		Formats         []mediaFormat
		AdaptiveFormats []mediaFormat
	}
}

func mediaURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Path != "/videoplayback" {
		return nil, false
	}
	hostname := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(hostname, ".googlevideo.com") || (u.Port() != "" && u.Port() != "443") {
		return nil, false
	}
	query := u.Query()
	if query.Get("sig") == "" && query.Get("signature") == "" {
		return nil, false
	}
	if _, err := strconv.ParseInt(query.Get("expire"), 10, 64); err != nil {
		return nil, false
	}
	return u, true
}

func (y YouTubeConfig) playerFormat(ctx context.Context, client *http.Client) (mediaFormat, string, string) {
	// Keep this profile aligned with the visionOS profile in the yt-dlp source.
	body := fmt.Sprintf(`{"videoId":%q,"context":{"client":{"clientName":"VISIONOS","clientVersion":"1.02","deviceMake":"Apple","deviceModel":"RealityDevice17,1","osName":"visionOS","osVersion":"26.5.23O471","hl":"en"}}}`, y.VideoID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, youtubePlayer, strings.NewReader(body))
	if err != nil {
		return mediaFormat{}, Inconclusive, "player_request"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", youtubeUserAgent)
	req.Header.Set("X-YouTube-Client-Name", "101")
	req.Header.Set("X-YouTube-Client-Version", "1.02")
	resp, err := client.Do(req)
	if err != nil {
		return mediaFormat{}, Unhealthy, networkReason(err, "player_connection_failure")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return mediaFormat{}, Inconclusive, fmt.Sprintf("player_http_%d", resp.StatusCode)
	}
	const playerLimit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, playerLimit+1))
	if err != nil {
		return mediaFormat{}, Unhealthy, networkReason(err, "player_read_failure")
	}
	var player playerResponse
	if len(data) > playerLimit || json.Unmarshal(data, &player) != nil {
		return mediaFormat{}, Inconclusive, "invalid_player_response"
	}
	if player.PlayabilityStatus.Status == "LOGIN_REQUIRED" {
		return mediaFormat{}, Inconclusive, "player_login_required"
	}
	if player.PlayabilityStatus.Status != "OK" {
		return mediaFormat{}, Inconclusive, "player_video_unavailable"
	}
	format := y.selectFormat(append(player.StreamingData.Formats, player.StreamingData.AdaptiveFormats...))
	if format.URL == "" {
		return mediaFormat{}, Inconclusive, "no_direct_media_url"
	}
	return format, Healthy, ""
}

func (y YouTubeConfig) selectFormat(formats []mediaFormat) mediaFormat {
	var best mediaFormat
	bestDistance := int(^uint(0) >> 1)
	for _, format := range formats {
		if format.Height < 1 || format.Height > 10000 {
			continue
		}
		kind, _, _ := mime.ParseMediaType(format.MimeType)
		if kind != "video/mp4" && kind != "video/webm" {
			continue
		}
		if size, err := strconv.ParseInt(format.ContentLength, 10, 64); err == nil && size < y.SampleBytes {
			continue
		}
		if _, valid := mediaURL(format.URL); !valid {
			continue
		}
		distance := format.Height - 360
		if distance < 0 {
			distance = -distance
		}
		if distance < bestDistance {
			best, bestDistance = format, distance
		}
	}
	return best
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (y YouTubeConfig) probe(ctx context.Context, p C.Proxy) ServiceResult {
	player := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialServiceTCP(ctx, p, addr)
		},
		TLSClientConfig:   &tls.Config{RootCAs: ca.GetCertPool()},
		ForceAttemptHTTP2: true, DisableCompression: true, MaxResponseHeaderBytes: 32 << 10,
	}
	defer player.CloseIdleConnections()
	client := &http.Client{Transport: player, CheckRedirect: noRedirect}
	result := y.check(ctx, func(ctx context.Context) (mediaFormat, string, string) {
		return y.playerFormat(ctx, client)
	}, func(ctx context.Context, protocol string, format mediaFormat) MediaResult {
		return y.fetchMedia(ctx, p, protocol, format)
	})
	for _, r := range result.YouTube {
		log.Debugln("[HealthCheck][YouTube] proxy=%s transport=%s status=%s reason=%s bytes=%d ttfb=%.1fms download=%.1fms speed=%.0fB/s",
			p.Name(), r.Transport, r.Status, r.Reason, r.Bytes, r.TTFBMS, r.DownloadMS, r.Speed)
	}
	return result
}

func (y YouTubeConfig) check(ctx context.Context, resolve func(context.Context) (mediaFormat, string, string), fetch func(context.Context, string, mediaFormat) MediaResult) ServiceResult {
	start := time.Now()
	transports := []string{y.Transport}
	if y.Transport == "both" || y.Transport == "auto" {
		transports = []string{"h2", "h3"}
	}
	results := make([]MediaResult, len(transports))
	pending := make([]int, len(transports))
	for i := range transports {
		pending[i] = i
	}
	var resolveMS float64
	for attempt := 0; attempt < 2 && len(pending) != 0; attempt++ {
		if attempt != 0 && ctx.Err() != nil {
			break
		}
		resolveStart := time.Now()
		format, status, reason := resolve(ctx)
		resolveMS += milliseconds(time.Since(resolveStart))

		var wg sync.WaitGroup
		for _, index := range pending {
			i := index
			if status != Healthy {
				results[i] = MediaResult{Transport: transports[i], Status: status, Reason: reason, ResolveMS: resolveMS}
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				result := fetch(ctx, transports[i], format)
				result.ResolveMS = resolveMS
				results[i] = result
			}()
		}
		wg.Wait()
		pending = pending[:0]
		for i, result := range results {
			if result.Reason == "signed_url_expired" || result.HTTPStatus == http.StatusForbidden {
				pending = append(pending, i)
			}
		}
	}
	result := ServiceResult{Status: Inconclusive, YouTube: results, TotalMS: milliseconds(time.Since(start))}
	var healthy int
	var delay float64
	for _, media := range results {
		if media.Status != Healthy {
			if result.Reason == "" || media.Status == Unhealthy {
				result.Status, result.Reason = media.Status, media.Reason
			}
			continue
		}
		score := media.TotalMS
		switch y.Selection {
		case "ttfb":
			score = media.TTFBMS
		case "throughput":
			score = 1000 * float64(y.SampleBytes) / media.Speed
		}
		if healthy == 0 || (y.Transport == "both" && score > result.Score) || (y.Transport != "both" && score < result.Score) {
			result.Score, delay = score, media.TotalMS
		}
		healthy++
	}
	if healthy > 0 && (y.Transport != "both" || healthy == len(transports)) {
		result.Status, result.Reason, result.Delay = Healthy, "", delayMillis(delay)
	}
	return result
}

func (y YouTubeConfig) fetchMedia(ctx context.Context, p C.Proxy, protocol string, format mediaFormat) MediaResult {
	r := MediaResult{Transport: protocol}
	u, valid := mediaURL(format.URL)
	if !valid {
		r.Status, r.Reason = Inconclusive, "invalid_media_url"
		return r
	}
	expiry, _ := strconv.ParseInt(u.Query().Get("expire"), 10, 64)
	if time.Now().Unix() >= expiry {
		r.Status, r.Reason = Inconclusive, "signed_url_expired"
		return r
	}

	tlsConfig := &tls.Config{RootCAs: ca.GetCertPool()}
	var connect, handshake time.Duration
	var stage string
	// A custom dial owns its timing and sockets until RoundTrip has returned.
	var timing sync.Mutex
	setTiming := func(c, h time.Duration, s string) {
		timing.Lock()
		connect, handshake, stage = c, h, s
		timing.Unlock()
	}
	var transport http.RoundTripper
	if protocol == "h2" {
		protocols := new(http.Protocols)
		protocols.SetHTTP2(true)
		tlsConfig.NextProtos = []string{"h2"}
		tr := &http.Transport{
			Protocols: protocols, TLSClientConfig: tlsConfig, DisableCompression: true, MaxResponseHeaderBytes: 32 << 10,
			DialTLSContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				start := time.Now()
				conn, err := dialServiceTCP(ctx, p, addr)
				connected := time.Since(start)
				if err != nil {
					setTiming(connected, 0, "tcp_failure")
					return nil, err
				}
				cfg := tlsConfig.Clone()
				cfg.ServerName = u.Hostname()
				secured := tls.Client(conn, cfg)
				start = time.Now()
				err = secured.HandshakeContext(ctx)
				setTiming(connected, time.Since(start), "tls_failure")
				if err == nil && secured.ConnectionState().NegotiatedProtocol != "h2" {
					err = errors.New("HTTP/2 ALPN not negotiated")
					setTiming(connected, time.Since(start), "protocol_mismatch")
				}
				if err != nil {
					_ = conn.Close()
					return nil, err
				}
				setTiming(connected, time.Since(start), "media_request_failure")
				return secured, nil
			},
		}
		defer tr.CloseIdleConnections()
		transport = tr
	} else {
		if !p.SupportUDP() {
			r.Status, r.Reason = Unhealthy, "udp_unavailable"
			return r
		}
		probeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		tr := &http3.Transport{
			TLSClientConfig: tlsConfig, DisableCompression: true, MaxResponseHeaderBytes: 32 << 10,
			Dial: func(ctx context.Context, addr string, cfg *tls.Config, qcfg *quic.Config) (*quic.Conn, error) {
				start := time.Now()
				pc, remote, err := listenServiceUDP(ctx, p, addr)
				connected := time.Since(start)
				if err != nil {
					setTiming(connected, 0, "udp_unavailable")
					return nil, err
				}
				qt := &quic.Transport{Conn: pc}
				closeSocket := contextutils.AfterFunc(probeCtx, func() {
					_ = qt.Close()
					_ = pc.Close()
				})
				start = time.Now()
				qc, err := qt.Dial(ctx, remote, cfg, qcfg)
				if err != nil {
					setTiming(connected, time.Since(start), "quic_failure")
					if closeSocket() {
						_ = qt.Close()
						_ = pc.Close()
					}
					return nil, err
				}
				setTiming(connected, time.Since(start), "media_request_failure")
				return qc, nil
			},
		}
		defer tr.Close()
		transport = tr
	}
	r = y.readMedia(ctx, transport, protocol, format)
	timing.Lock()
	r.ConnectMS, r.HandshakeMS = milliseconds(connect), milliseconds(handshake)
	if r.Reason == "media_request_failure" && stage != "" {
		r.Reason = stage
	}
	timing.Unlock()
	return r
}

func (y YouTubeConfig) readMedia(ctx context.Context, transport http.RoundTripper, protocol string, format mediaFormat) (r MediaResult) {
	r = MediaResult{Transport: protocol, Status: Unhealthy}
	start := time.Now()
	defer func() {
		if r.TotalMS == 0 {
			r.TotalMS = milliseconds(time.Since(start))
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, format.URL, nil)
	if err != nil {
		r.Status, r.Reason = Inconclusive, "invalid_media_url"
		return r
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", y.SampleBytes-1))
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", youtubeUserAgent)
	var firstByte time.Time
	var traceMu sync.Mutex
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotFirstResponseByte: func() {
			traceMu.Lock()
			firstByte = time.Now()
			traceMu.Unlock()
		},
	}))
	resp, err := transport.RoundTrip(req)
	if err != nil {
		r.Reason = networkReason(err, "media_request_failure")
		return r
	}
	defer resp.Body.Close()
	bodyStart := time.Now()
	traceMu.Lock()
	if firstByte.IsZero() {
		firstByte = bodyStart
	}
	r.TTFBMS = milliseconds(firstByte.Sub(start))
	traceMu.Unlock()
	r.Protocol, r.HTTPStatus = resp.Proto, resp.StatusCode
	if (protocol == "h2" && resp.ProtoMajor != 2) || (protocol == "h3" && resp.ProtoMajor != 3) {
		r.Reason = "protocol_mismatch"
		return r
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if !mediaContentRange(resp.Header.Get("Content-Range"), y.SampleBytes) {
			r.Reason = "invalid_content_range"
			return r
		}
	case http.StatusOK:
		if resp.Header.Get("Content-Range") != "" {
			r.Reason = "invalid_content_range"
			return r
		}
	default:
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			r.Status = Inconclusive
		}
		r.Reason = fmt.Sprintf("media_http_%d", resp.StatusCode)
		return r
	}
	kind, _, _ := mime.ParseMediaType(format.MimeType)
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if (kind != "video/mp4" && kind != "video/webm") || (contentType != kind && contentType != "application/octet-stream") {
		r.Reason = "invalid_media_type"
		return r
	}

	sample := make([]byte, y.SampleBytes)
	n, err := io.ReadFull(resp.Body, sample)
	finished := time.Now()
	elapsed := finished.Sub(bodyStart)
	r.TotalMS = milliseconds(finished.Sub(start))
	r.Bytes, r.DownloadMS = int64(n), milliseconds(elapsed)
	if elapsed > 0 {
		r.Speed = float64(n) / elapsed.Seconds()
	}
	if err != nil {
		r.Reason = networkReason(err, "short_media_body")
		return r
	}
	if ctx.Err() != nil {
		r.Reason = networkReason(ctx.Err(), "timeout")
		return r
	}
	if !hasMediaPrefix(kind, sample) {
		r.Reason = "invalid_media_prefix"
		return r
	}
	if r.Speed < float64(y.MinSpeed) {
		r.Reason = "minimum_speed"
		return r
	}
	r.Status = Healthy
	return r
}

func mediaContentRange(value string, size int64) bool {
	rangePart, length, ok := strings.Cut(value, "/")
	if !ok || rangePart != fmt.Sprintf("bytes 0-%d", size-1) {
		return false
	}
	total, err := strconv.ParseInt(length, 10, 64)
	return length == "*" || (err == nil && total >= size)
}

func hasMediaPrefix(kind string, data []byte) bool {
	if kind == "video/webm" {
		// A stream beginning at byte zero must contain an EBML header and a
		// Cluster with room for media data in the requested prefix.
		return len(data) >= 64 && bytes.Equal(data[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) &&
			bytes.Contains(data[:64], []byte{0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'}) &&
			bytes.Index(data, []byte{0x1f, 0x43, 0xb6, 0x75}) > 0
	}
	if len(data) < 16 || string(data[4:8]) != "ftyp" || binary.BigEndian.Uint32(data[:4]) < 16 {
		return false
	}
	for len(data) >= 8 {
		n := uint64(binary.BigEndian.Uint32(data[:4]))
		kind := string(data[4:8])
		header := uint64(8)
		if n == 1 && len(data) >= 16 {
			n, header = binary.BigEndian.Uint64(data[8:16]), 16
		}
		if kind == "mdat" {
			return uint64(len(data)) > header && (n == 0 || n > header)
		}
		if n < header || n > uint64(len(data)) {
			break
		}
		data = data[n:]
	}
	return false
}

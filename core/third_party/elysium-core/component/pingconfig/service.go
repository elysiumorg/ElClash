package pingconfig

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	C "github.com/metacubex/mihomo/constant"
)

func IsSpecialized(raw map[string]any) bool {
	kind, _ := raw["type"].(string)
	return kind == "youtube"
}

type ServiceConfig struct {
	Type    string
	YouTube YouTubeConfig
}

type YouTubeConfig struct {
	VideoID     string `ping:"video-id,omitempty" json:"videoId"`
	Transport   string `ping:"transport,omitempty" json:"transport"`
	SampleBytes int64  `ping:"sample-bytes,omitempty" json:"sampleBytes"`
	MinSpeed    int64  `ping:"min-speed,omitempty" json:"minSpeed"`
	Selection   string `ping:"selection,omitempty" json:"selection"`
}

const (
	Unknown      = "unknown"
	Healthy      = "healthy"
	Unhealthy    = "unhealthy"
	Inconclusive = "inconclusive"
)

type ServiceResult struct {
	Status string    `json:"status"`
	Reason string    `json:"reason,omitempty"`
	Time   time.Time `json:"time"`
	Delay  uint16    `json:"delay,omitempty"`
	// Score is measured in milliseconds. Throughput is converted to sample time.
	Score float64 `json:"-"`

	YouTube []MediaResult `json:"youtube,omitempty"`

	TotalMS float64 `json:"totalMs"`
}

type MediaResult struct {
	Transport   string  `json:"transport"`
	Status      string  `json:"status"`
	Reason      string  `json:"reason,omitempty"`
	Protocol    string  `json:"protocol,omitempty"`
	HTTPStatus  int     `json:"httpStatus,omitempty"`
	ResolveMS   float64 `json:"mediaUrlMs"`
	ConnectMS   float64 `json:"connectMs"`
	HandshakeMS float64 `json:"handshakeMs"`
	TTFBMS      float64 `json:"ttfbMs"`
	DownloadMS  float64 `json:"downloadMs"`
	TotalMS     float64 `json:"totalMs"`
	Bytes       int64   `json:"bytes"`
	Speed       float64 `json:"bytesPerSecond"`
}

var videoIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

func youtubeVideoID(destination string) (string, error) {
	u, err := url.Parse(destination)
	var id string
	if err == nil && u.Scheme == "https" && u.User == nil {
		switch u.Host {
		case "www.youtube.com", "youtube.com", "m.youtube.com":
			if u.Path == "/watch" {
				id = u.Query().Get("v")
			}
		case "youtu.be":
			id = strings.TrimPrefix(u.Path, "/")
		}
	}
	if !videoIDPattern.MatchString(id) {
		return "", fmt.Errorf("ping-config: youtube destination must be an HTTPS watch or share URL with a valid video ID")
	}
	return id, nil
}

func parseService(r rawProfile) (*ServiceConfig, error) {
	c := &ServiceConfig{Type: r.Type}
	y := r.YouTube
	if y.VideoID != "" && !videoIDPattern.MatchString(y.VideoID) {
		return nil, fmt.Errorf("ping-config: invalid youtube video-id")
	}
	switch y.Transport {
	case "":
		y.Transport = "auto"
	case "h2", "h3", "both", "auto":
	default:
		return nil, fmt.Errorf("ping-config: invalid youtube transport")
	}
	switch y.SampleBytes {
	case 0:
		y.SampleBytes = 256 << 10
	case 256 << 10, 512 << 10, 1 << 20:
	default:
		return nil, fmt.Errorf("ping-config: youtube sample-bytes must be 262144, 524288 or 1048576")
	}
	if y.MinSpeed < 0 {
		return nil, fmt.Errorf("ping-config: youtube min-speed must be nonnegative")
	}
	switch y.Selection {
	case "":
		y.Selection = "download-time"
	case "download-time", "throughput", "ttfb":
	default:
		return nil, fmt.Errorf("ping-config: invalid youtube selection")
	}
	c.YouTube = y
	return c, nil
}

type ServiceProbe func(context.Context, C.Proxy) ServiceResult

func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func delayMillis(ms float64) uint16 {
	switch {
	case ms < 1:
		return 1
	case ms > 65534:
		return 65534
	default:
		return uint16(ms)
	}
}

func (c *ServiceConfig) Probe(ctx context.Context, p C.Proxy) ServiceResult {
	return c.YouTube.probe(ctx, p)
}

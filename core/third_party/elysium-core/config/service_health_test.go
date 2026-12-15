package config

import (
	"strings"
	"testing"

	"github.com/metacubex/mihomo/adapter/outboundgroup"
)

func TestRemovedDiscordVoiceProfile(t *testing.T) {
	_, err := Parse([]byte(`
proxy-groups:
  - name: voice
    type: url-test
    proxies: [DIRECT]
    ping-config:
      type: discord-voice
      discord-voice:
        mode: voice-session
        bot-token-env: TEST_DISCORD_TOKEN
        guild-id: "123456789123456789"
        channel-id: "223456789123456789"
`))
	if err == nil || !strings.Contains(err.Error(), `unsupported type "discord-voice"`) {
		t.Fatalf("want unsupported profile type, got %v", err)
	}
}

func TestServiceGroupsAndHTTPProfiles(t *testing.T) {
	cfg, err := Parse([]byte(`
proxies:
  - name: local
    type: direct
proxy-providers:
  inline-test:
    type: inline
    payload:
      - name: via-provider
        type: direct
proxy-groups:
  - name: yt
    type: url-test
    use: [nested, inline-test]
    url: https://example.test/204
    ping-config:
      type: youtube
      destination: https://youtu.be/aqz-KE-bpKQ?si=share
  - name: http
    type: url-test
    url: https://example.test/204
    proxies: [local]
    ping-config:
      type: http
      sampling: 2
  - name: nested
    type: select
    proxies: [local]
`))
	if err != nil {
		t.Fatal(err)
	}
	profile := cfg.PingProfiles.Lookup("https://example.test/204")
	if cfg.PingProfiles.Len() != 1 || profile == nil || profile.Group != "http" {
		t.Fatal("specialized group affected the HTTP registry")
	}
	group := cfg.Proxies["yt"].Adapter().(*outboundgroup.URLTest)
	if group.PingProfile().Service.YouTube.VideoID != "aqz-KE-bpKQ" {
		t.Fatal("short URL did not resolve to the configured video ID")
	}
	proxies := group.Proxies()
	if len(proxies) != 2 || proxies[0].Name() != "local" || proxies[1].Name() != "via-provider" || group.Now() != "" {
		t.Fatalf("provider membership or initial selection is wrong: %v", proxies)
	}
}

func TestServiceCompatibleProviderCycle(t *testing.T) {
	_, err := Parse([]byte(`
proxy-groups:
  - name: loop
    type: url-test
    use: [nested]
    ping-config:
      type: youtube
      youtube:
        video-id: aqz-KE-bpKQ
  - name: nested
    type: select
    proxies: [loop]
`))
	if err == nil {
		t.Fatal("accepted recursive group via compatible provider")
	}
}

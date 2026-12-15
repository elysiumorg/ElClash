package route

import (
	"encoding/json"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/tunnel"

	"github.com/metacubex/http"
	"github.com/metacubex/http/httptest"
)

func TestServiceDelayAPI(t *testing.T) {
	var hits atomic.Int64
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer httpServer.Close()

	cfg, err := config.Parse([]byte(`
proxies:
  - name: local
    type: direct
proxy-groups:
  - name: video
    type: url-test
    proxies: [REJECT]
    ping-config:
      type: youtube
      youtube:
        video-id: aqz-KE-bpKQ
`))
	if err != nil {
		t.Fatal(err)
	}
	oldProxies, oldProviders := tunnel.Proxies(), tunnel.Providers()
	tunnel.UpdateProxies(cfg.Proxies, cfg.Providers)
	defer tunnel.UpdateProxies(oldProxies, oldProviders)

	query := url.Values{"url": {httpServer.URL}, "timeout": {"1500"}}.Encode()
	for _, tc := range []struct {
		handler http.Handler
		status  int
	}{
		{proxyRouter(), http.StatusServiceUnavailable},
		{groupRouter(), http.StatusGatewayTimeout},
	} {
		recorder := httptest.NewRecorder()
		tc.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/video/delay?"+query, nil))
		if recorder.Code != tc.status {
			t.Fatalf("status=%d want=%d body=%s", recorder.Code, tc.status, recorder.Body)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("specialized delay request reached HTTP test URL")
	}

	recorder := httptest.NewRecorder()
	groupRouter().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/video", nil))
	var state struct {
		Alive         bool
		Now           string
		ServiceHealth map[string]struct {
			Status string
			Reason string
		}
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	result := state.ServiceHealth["REJECT"]
	if state.Alive || state.Now != "" || result.Status != "unhealthy" || result.Reason == "" {
		t.Fatalf("unexpected state: %s", recorder.Body)
	}

	// The ordinary per-node API still runs the caller's HTTP test.
	recorder = httptest.NewRecorder()
	proxyRouter().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/local/delay?"+query, nil))
	if recorder.Code != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("HTTP control failed: status=%d hits=%d", recorder.Code, hits.Load())
	}
}

package tunnel

import (
	"testing"

	C "github.com/metacubex/mihomo/constant"
)

type noUDPServiceGroup struct {
	C.Proxy
	specialized bool
}

func (p *noUDPServiceGroup) Adapter() C.ProxyAdapter        { return p }
func (*noUDPServiceGroup) Type() C.AdapterType              { return C.URLTest }
func (*noUDPServiceGroup) Name() string                     { return "service" }
func (*noUDPServiceGroup) SupportUDP() bool                 { return false }
func (*noUDPServiceGroup) Unwrap(*C.Metadata, bool) C.Proxy { return nil }
func (p *noUDPServiceGroup) HasServiceCheck() bool          { return p.specialized }

func TestServiceGroupUDPDoesNotFallThroughToDirect(t *testing.T) {
	direct := &auditOutbound{tp: C.Direct}
	metadata := &C.Metadata{NetWork: C.UDP, Host: "service.example"}
	rule := &auditRule{host: metadata.Host, outbound: "service"}
	for _, specialized := range []bool{false, true} {
		service := &noUDPServiceGroup{specialized: specialized}
		outbounds := map[string]C.Proxy{"service": service, "DIRECT": direct}
		got, _, err := match(metadata, C.RuleMatchHelper{}, outbounds, []C.Rule{rule}, nil)
		if specialized {
			if got != nil || err == nil {
				t.Fatalf("specialized: got %T, err=%v", got, err)
			}
		} else if err != nil || got != direct {
			t.Fatalf("ordinary: got %T, err=%v", got, err)
		}
	}
}

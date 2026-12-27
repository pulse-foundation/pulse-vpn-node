package mihomo

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func TestAnyTLSRenderAndRenewal(t *testing.T) {
	now := time.Now()
	ca, err := node.NewIPTLS("2001:db8::1", now)
	if err != nil {
		t.Fatal(err)
	}
	password := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	tcp := &node.TCP{Listen: "::", Port: 8443, AnyTLS: ca, Users: []node.User{{Name: "alice", Activation: 2, AnyTLSPassword: password}}}
	leaf, err := issueLeaf(tcp, now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := render("127.0.0.1:19090", "controller-secret", tcp, "pulse-tcp-1", leaf)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Listeners []struct {
			Type        string
			Users       map[string]string
			Certificate string
			Key         string `json:"private-key"`
		}
		Rules []string
	}
	if json.Unmarshal(raw, &config) != nil || len(config.Listeners) != 1 || len(config.Rules) != 2 || config.Rules[0] != "AND,((IN-NAME,pulse-tcp-1),(IN-USER,alice.2)),DIRECT" || config.Rules[1] != "MATCH,REJECT" {
		t.Fatal("invalid activation allowlist")
	}
	listener := config.Listeners[0]
	if listener.Type != "anytls" || listener.Users["alice.2"] != password || strings.Contains(string(raw), ca.CAPrivateKey) {
		t.Fatal("invalid listener or leaked CA key")
	}
	first, err := tls.X509KeyPair([]byte(listener.Certificate), []byte(listener.Key))
	if err != nil || len(first.Certificate) != 2 {
		t.Fatal("invalid leaf or chain")
	}
	renewal := leaf.renewAt.Add(10 * 24 * time.Hour)
	next, err := issueLeaf(tcp, renewal)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair([]byte(next.chain), []byte(next.key))
	if err != nil || pair.Leaf.Equal(first.Leaf) || len(pair.Certificate) != 2 {
		t.Fatal("leaf renewal failed")
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(ca.CACertificate))
	if _, err = pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: renewal, DNSName: ca.IP}); err != nil {
		t.Fatal("renewal changed trust")
	}
	other, err := node.NewIPTLS(ca.IP, now)
	if err != nil {
		t.Fatal(err)
	}
	changed := *tcp
	changed.AnyTLS = other
	if sameListener(tcp, &changed) {
		t.Fatal("CA change retained generation")
	}
	changed = *tcp
	changed.Users = nil
	if !sameListener(tcp, &changed) {
		t.Fatal("user update changed generation")
	}
}

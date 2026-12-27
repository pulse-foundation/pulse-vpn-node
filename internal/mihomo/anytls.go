package mihomo

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

type tlsLeaf struct {
	chain, key string
	renewAt    time.Time
}

func issueLeaf(settings *node.TCP, now time.Time) (tlsLeaf, error) {
	if settings == nil || settings.AnyTLS == nil {
		return tlsLeaf{}, nil
	}
	bundle, expiry, err := settings.AnyTLS.IssueLeaf(now)
	if err != nil {
		return tlsLeaf{}, err
	}
	chain, key, ok := strings.Cut(string(bundle), "-----BEGIN PRIVATE KEY-----")
	if !ok {
		return tlsLeaf{}, node.ErrInvalid
	}
	leaf := tlsLeaf{chain: chain, key: "-----BEGIN PRIVATE KEY-----" + key}
	// A CA-limited leaf cannot be extended by issuing another leaf.
	if !expiry.Before(now.AddDate(1, 0, 0)) {
		leaf.renewAt = expiry.Add(-30 * 24 * time.Hour)
	}
	return leaf, nil
}

func (p *Process) RenewalDue() bool {
	p.stateMu.RLock()
	defer p.stateMu.RUnlock()
	return !p.leaf.renewAt.IsZero() && !time.Now().Before(p.leaf.renewAt)
}

func verifyAnyTLS(ctx context.Context, settings *node.TCP, leaf tlsLeaf) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(settings.AnyTLS.CACertificate)) {
		return node.ErrInvalid
	}
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: time.Second}, Config: &tls.Config{RootCAs: roots, ServerName: settings.AnyTLS.IP, MinVersion: tls.VersionTLS12}}
	conn, err := dialer.DialContext(ctx, "tcp", settings.ProbeAddress())
	if err != nil {
		return errors.New("AnyTLS listener verification failed")
	}
	defer conn.Close()
	chain := conn.(*tls.Conn).ConnectionState().PeerCertificates
	expected, _ := pem.Decode([]byte(leaf.chain))
	ca, _ := pem.Decode([]byte(settings.AnyTLS.CACertificate))
	if expected == nil || ca == nil || len(chain) != 2 || !bytes.Equal(chain[0].Raw, expected.Bytes) || !bytes.Equal(chain[1].Raw, ca.Bytes) {
		return errors.New("unexpected AnyTLS certificate chain")
	}
	return nil
}

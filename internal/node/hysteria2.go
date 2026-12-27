package node

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/netip"
	"time"
)

type Hysteria2Settings struct {
	Enabled       bool   `json:"enabled"`
	IP            string `json:"ip"`
	CACertificate string `json:"caCertificate"`
	CAPrivateKey  string `json:"caPrivateKey"`
}

type Hysteria2Credential struct {
	Name     string `json:"name"`
	UUID     string `json:"uuid"`
	Password string `json:"hysteria2Password"`
}

type Hysteria2Change struct {
	Key              string                `json:"-"`
	ExpectedRevision int64                 `json:"expectedRevision"`
	Enabled          bool                  `json:"enabled"`
	IP               string                `json:"ip,omitempty"`
	Credentials      []Hysteria2Credential `json:"credentials,omitempty"`
}

func (s Hysteria2Settings) tls() IPTLS {
	return IPTLS{IP: s.IP, CACertificate: s.CACertificate, CAPrivateKey: s.CAPrivateKey}
}
func (s Hysteria2Settings) Validate(now time.Time) error { return s.tls().Validate(now) }
func (s Hysteria2Settings) IssueLeaf(now time.Time) ([]byte, time.Time, error) {
	return s.tls().IssueLeaf(now)
}

func ValidIP(value string) bool {
	ip, err := netip.ParseAddr(value)
	return err == nil && ip.Zone() == "" && !ip.Is4In6() && (ip.IsGlobalUnicast() || ip.IsLoopback())
}

func PasswordHash(password string) (string, error) {
	if len(password) != 43 {
		return "", ErrInvalid
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(password)
	if err != nil || len(secret) != 32 {
		return "", ErrInvalid
	}
	hash := sha256.Sum256([]byte(password))
	return hex.EncodeToString(hash[:]), nil
}

type Hysteria2View struct {
	Revision        int64  `json:"revision"`
	AppliedRevision int64  `json:"appliedRevision"`
	Enabled         bool   `json:"enabled"`
	Ready           bool   `json:"ready"`
	IP              string `json:"ip,omitempty"`
	CACertificate   string `json:"caCertificate,omitempty"`
	Version         string `json:"version,omitempty"`
}

type Hysteria2Store interface {
	ChangeHysteria2(context.Context, Hysteria2Change) (Operation, error)
}

type Hysteria2Runtime interface {
	// Reconcile also checks child health and retries unfinished revocations on
	// unchanged snapshots. Revision zero signals stale policy during a storage outage.
	Reconcile(context.Context, UserSnapshot) error
	Ready() (int64, string)
	Stop(context.Context)
}

func (m *UserManager) WithHysteria2(runtime Hysteria2Runtime) {
	m.hy = runtime
}

func (m *UserManager) Hysteria2Supported() bool {
	_, ok := m.store.(Hysteria2Store)
	return m.Managed() && ok && m.hy != nil
}

func (m *UserManager) Hysteria2Ready() *bool {
	if !m.Hysteria2Supported() {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.hyEnabled {
		return nil
	}
	revision, version := m.hy.Ready()
	ready := revision == m.hyRevision && version != ""
	return &ready
}

func (m *UserManager) Hysteria2View(ctx context.Context) (Hysteria2View, error) {
	if !m.Hysteria2Supported() {
		return Hysteria2View{}, ErrUnavailable
	}
	s, err := m.store.Snapshot(ctx)
	if err != nil {
		return Hysteria2View{}, err
	}
	view := Hysteria2View{Revision: s.Revision, AppliedRevision: m.Status().AppliedRevision}
	if settings := s.Hysteria2; settings != nil {
		view.Enabled = settings.Enabled
		view.IP = settings.IP
		view.CACertificate = settings.CACertificate
		revision, version := m.hy.Ready()
		if view.Enabled && revision == s.Revision && version != "" {
			view.Ready = true
			view.Version = version
		}
	}
	return view, nil
}

func (m *UserManager) ChangeHysteria2(ctx context.Context, c Hysteria2Change) (Operation, error) {
	if !m.Hysteria2Supported() {
		return Operation{}, ErrUnavailable
	}
	return m.store.(Hysteria2Store).ChangeHysteria2(ctx, c)
}

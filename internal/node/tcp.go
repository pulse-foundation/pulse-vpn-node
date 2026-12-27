package node

import (
	"context"
	"net"
	"strconv"
)

const (
	ProtocolVLESS      = "vless"
	ProtocolAnyTLS     = "anytls"
	TCPProtocolVersion = 1
)

type TCP struct {
	Listen string
	Port   int
	Users  []User
	VLESS  *VLESSSettings
	AnyTLS *IPTLS
}

type VLESSSettings struct {
	Reality   Reality
	Transport ConnectionTransport
}

// TCP converts the legacy startup file and persisted VLESS format.
func (v *VLESS) TCP() *TCP {
	if v == nil {
		return nil
	}
	return &TCP{Listen: v.Listen, Port: v.Port, Users: v.Users, VLESS: &VLESSSettings{Reality: v.Reality, Transport: v.EffectiveTransport()}}
}

func (t TCP) Validate() error {
	if (t.VLESS == nil) == (t.AnyTLS == nil) {
		return ErrInvalid
	}
	if t.VLESS != nil {
		return VLESS{Listen: t.Listen, Port: t.Port, Users: t.Users, Transport: t.VLESS.Transport, Reality: t.VLESS.Reality}.Validate()
	}
	if net.ParseIP(t.Listen) == nil || t.Port < 1 || t.Port > 65535 || len(t.Users) > 1024 || !t.AnyTLS.validAuthority() {
		return ErrInvalid
	}
	names, passwords := map[string]bool{}, map[string]bool{}
	for _, u := range t.Users {
		if _, err := PasswordHash(u.AnyTLSPassword); err != nil || u.Activation < 0 || !namePattern.MatchString(u.Name) || names[u.Name] || passwords[u.AnyTLSPassword] || u.UUID != "" {
			return ErrInvalid
		}
		names[u.Name] = true
		passwords[u.AnyTLSPassword] = true
	}
	return nil
}

func (t TCP) Address() string { return net.JoinHostPort(t.Listen, strconv.Itoa(t.Port)) }
func (t TCP) ProbeAddress() string {
	host := t.Listen
	if host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if host == "::" {
		host = "::1"
	}
	return net.JoinHostPort(host, strconv.Itoa(t.Port))
}

type PublicTLS struct {
	IP            string `json:"ip"`
	CACertificate string `json:"caCertificate"`
}

type RealityInput struct {
	Destination string   `json:"destination"`
	ServerNames []string `json:"serverNames"`
}

type AnyTLSCredential struct {
	Name     string `json:"name"`
	UUID     string `json:"uuid"`
	Password string `json:"anytlsPassword"`
}

type TCPChange struct {
	Key              string             `json:"-"`
	ExpectedRevision int64              `json:"expectedRevision"`
	Protocol         string             `json:"protocol"`
	ListenPort       int                `json:"listenPort"`
	Transport        *TransportInput    `json:"transport,omitempty"`
	Reality          *RealityInput      `json:"reality,omitempty"`
	IP               string             `json:"ip,omitempty"`
	Credentials      []AnyTLSCredential `json:"credentials,omitempty"`
}

func (c TCPChange) Validate() error {
	if c.ExpectedRevision < 1 || c.ListenPort < 1 || c.ListenPort > 65535 {
		return ErrInvalid
	}
	switch c.Protocol {
	case ProtocolVLESS:
		if c.Transport == nil || c.IP != "" || c.Credentials != nil {
			return ErrInvalid
		}
		_, err := c.Transport.Settings()
		return err
	case ProtocolAnyTLS:
		if c.Transport != nil || c.Reality != nil || !ValidIP(c.IP) || len(c.Credentials) > 1024 {
			return ErrInvalid
		}
		return nil
	}
	return ErrInvalid
}

type TCPStore interface {
	ChangeTCP(context.Context, TCPChange, func(int) error) (Operation, error)
}

func (m *UserManager) TCPSupported() bool {
	_, ok := m.store.(TCPStore)
	return ok && m.Managed()
}
func (m *UserManager) ChangeTCP(ctx context.Context, c TCPChange) (Operation, error) {
	if !m.TCPSupported() {
		return Operation{}, ErrUnavailable
	}
	return m.store.(TCPStore).ChangeTCP(ctx, c, m.validatePort)
}

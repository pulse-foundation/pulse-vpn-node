package node

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
)

// Connection is the public, credential-free description of a verified listener.
// User reconciliation never changes its transport settings.
type Connection struct {
	Protocol   string               `json:"protocol"`
	Transport  *ConnectionTransport `json:"transport,omitempty"`
	ListenPort int                  `json:"listenPort"`
	Reality    *ConnectionReality   `json:"reality,omitempty"`
	TLS        *PublicTLS           `json:"tls,omitempty"`
}
type ConnectionTransport struct {
	Type string `json:"type"`
	Flow string `json:"flow,omitempty"`
	Mode string `json:"mode,omitempty"`
	Path string `json:"path,omitempty"`
}
type ConnectionReality struct {
	PublicKey   string   `json:"publicKey"`
	ShortIDs    []string `json:"shortIds"`
	ServerNames []string `json:"serverNames"`
}

// DescribeConnection validates applied settings and copies only public fields.
func DescribeConnection(v *TCP) (*Connection, error) {
	if v == nil {
		return nil, nil
	}
	if err := v.Validate(); err != nil {
		return nil, errors.New("invalid connection settings")
	}
	if v.AnyTLS != nil {
		return &Connection{Protocol: ProtocolAnyTLS, ListenPort: v.Port, TLS: &PublicTLS{IP: v.AnyTLS.IP, CACertificate: v.AnyTLS.CACertificate}}, nil
	}
	transport := v.VLESS.Transport
	reality := v.VLESS.Reality
	public, err := reality.publicKey()
	if err != nil {
		return nil, err
	}
	return &Connection{
		Protocol: "vless", Transport: &transport, ListenPort: v.Port,
		Reality: &ConnectionReality{PublicKey: public, ShortIDs: append([]string(nil), reality.ShortIDs...), ServerNames: append([]string(nil), reality.ServerNames...)},
	}, nil
}

func (r Reality) publicKey() (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(r.PrivateKey)
	if err != nil {
		return "", ErrInvalid
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", ErrInvalid
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}

const (
	ConnectionTransportVersion = 1
	TransportRAW               = "raw"
	TransportXHTTP             = "xhttp"
)

func SupportedTransports() []string {
	return []string{TransportRAW, TransportXHTTP}
}

var pathPattern = regexp.MustCompile(`^/([a-zA-Z0-9_-]+/)+$`)

// TransportInput excludes client-controlled flow and arbitrary core settings.
type TransportInput struct {
	Type string `json:"type"`
	Mode string `json:"mode,omitempty"`
	Path string `json:"path,omitempty"`
}

// Keep the RAW request shape strict even when a caller sends empty XHTTP
// fields. Their presence would otherwise disappear from the idempotency hash.
func (input *TransportInput) UnmarshalJSON(data []byte) error {
	var fields map[string]string
	if err := json.Unmarshal(data, &fields); err != nil {
		return ErrInvalid
	}
	*input = TransportInput{Type: fields["type"], Mode: fields["mode"], Path: fields["path"]}
	switch input.Type {
	case TransportRAW:
		if len(fields) != 1 {
			return ErrInvalid
		}
	case TransportXHTTP:
		if len(fields) != 3 {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	_, err := input.Settings()
	return err
}

func (input TransportInput) Settings() (ConnectionTransport, error) {
	switch input.Type {
	case TransportRAW:
		if input.Mode == "" && input.Path == "" {
			return ConnectionTransport{Type: TransportRAW, Flow: VisionFlow}, nil
		}
	case TransportXHTTP:
		if input.Mode == "auto" && len(input.Path) <= 128 && pathPattern.MatchString(input.Path) {
			return ConnectionTransport{Type: TransportXHTTP, Mode: input.Mode, Path: input.Path}, nil
		}
	}
	return ConnectionTransport{}, ErrInvalid
}

type TransportChange struct {
	Key              string         `json:"-"`
	ExpectedRevision int64          `json:"expectedRevision"`
	Transport        TransportInput `json:"transport"`
}

// ConnectionChange creates or reasserts the singleton with identical settings.
type ConnectionChange struct {
	Key              string         `json:"-"`
	ExpectedRevision int64          `json:"expectedRevision"`
	Transport        TransportInput `json:"transport"`
	ListenPort       int            `json:"listenPort"`
	Reality          RealityInput   `json:"reality"`
}

func (c ConnectionChange) NewSettings() (*VLESS, error) {
	transport, err := c.Transport.Settings()
	if err != nil {
		return nil, err
	}
	reality, err := newReality(c.Reality.Destination, c.Reality.ServerNames)
	if err != nil {
		return nil, err
	}
	v := &VLESS{Transport: transport, Listen: "0.0.0.0", Port: c.ListenPort, Users: []User{}, Reality: reality}
	if v.Validate() != nil {
		return nil, ErrInvalid
	}
	return v, nil
}

func newReality(destination string, names []string) (Reality, error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return Reality{}, ErrUnavailable
	}
	var short [8]byte
	if _, err = rand.Read(short[:]); err != nil {
		return Reality{}, ErrUnavailable
	}
	return Reality{Destination: destination, ServerNames: append([]string(nil), names...), PrivateKey: base64.RawURLEncoding.EncodeToString(key.Bytes()), ShortIDs: []string{hex.EncodeToString(short[:])}}, nil
}

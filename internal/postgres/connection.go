package postgres

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"slices"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

// Keep the inactive protocol's trust material in SQL only. The runtime
// receives exactly one branch and the user list from node_users.
type savedConnection struct {
	Protocol string       `json:"protocol"`
	VLESS    *node.VLESS  `json:"vless,omitempty"`
	AnyTLS   *savedAnyTLS `json:"anytls,omitempty"`
}

type savedAnyTLS struct {
	Listen string `json:"listen"`
	Port   int    `json:"port"`
	node.IPTLS
}

func (s savedConnection) active() *node.TCP {
	switch s.Protocol {
	case node.ProtocolVLESS:
		return s.VLESS.TCP()
	case node.ProtocolAnyTLS:
		if s.AnyTLS != nil {
			return &node.TCP{Listen: s.AnyTLS.Listen, Port: s.AnyTLS.Port, AnyTLS: &s.AnyTLS.IPTLS}
		}
	}
	return nil
}

func (s savedConnection) validate() error {
	if s.active() == nil {
		return node.ErrInvalid
	}
	if v := s.VLESS; v != nil && (v.Users == nil || len(v.Users) != 0 || v.Transport.Type == "" || v.Validate() != nil) {
		return node.ErrInvalid
	}
	if a := s.AnyTLS; a != nil {
		if (&node.TCP{Listen: a.Listen, Port: a.Port, AnyTLS: &a.IPTLS}).Validate() != nil {
			return node.ErrInvalid
		}
		if s.VLESS != nil && (a.Listen != s.VLESS.Listen || a.Port != s.VLESS.Port) {
			return node.ErrInvalid
		}
	}
	return nil
}

func encodeConnection(v *node.VLESS) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	settings := *v
	settings.Users = []node.User{}
	settings.Transport = v.EffectiveTransport()
	if settings.Validate() != nil {
		return nil, node.ErrInvalid
	}
	return json.Marshal(savedConnection{Protocol: node.ProtocolVLESS, VLESS: &settings})
}

func decodeConnection(data []byte) (savedConnection, error) {
	var s savedConnection
	if data == nil {
		return s, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&s) != nil || s.validate() != nil {
		return savedConnection{}, node.ErrUnavailable
	}
	return s, nil
}

func (s *savedConnection) selectVLESS(c node.TCPChange) error {
	transport, err := c.Transport.Settings()
	if err != nil {
		return err
	}
	if s.VLESS == nil {
		if c.Reality == nil {
			return node.ErrInvalid
		}
		v, err := (node.ConnectionChange{Transport: *c.Transport, ListenPort: c.ListenPort, Reality: *c.Reality}).NewSettings()
		if err != nil {
			return err
		}
		if s.AnyTLS != nil {
			v.Listen = s.AnyTLS.Listen
		}
		s.VLESS = v
	} else {
		if c.Reality != nil && (s.VLESS.Reality.Destination != c.Reality.Destination || !slices.Equal(s.VLESS.Reality.ServerNames, c.Reality.ServerNames)) {
			return node.ErrConflict
		}
		s.VLESS.Transport = transport
	}
	s.Protocol = node.ProtocolVLESS
	return nil
}

func (s *savedConnection) selectAnyTLS(c node.TCPChange) error {
	address, err := netip.ParseAddr(c.IP)
	if err != nil {
		return node.ErrInvalid
	}
	ip := address.String()
	if s.AnyTLS == nil {
		tls, err := node.NewIPTLS(ip, time.Now())
		if err != nil {
			return err
		}
		listen := "0.0.0.0"
		if s.VLESS != nil {
			listen = s.VLESS.Listen
		}
		s.AnyTLS = &savedAnyTLS{Listen: listen, Port: c.ListenPort, IPTLS: *tls}
	} else {
		if s.Protocol == node.ProtocolAnyTLS && s.AnyTLS.IP != ip {
			return node.ErrConflict
		}
		s.AnyTLS.IP = ip
	}
	if err := s.AnyTLS.Validate(time.Now()); err != nil {
		return err
	}
	s.Protocol = node.ProtocolAnyTLS
	return nil
}

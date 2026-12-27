package postgres

import (
	"bytes"
	"encoding/json"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

// Users are stored only in node_users. Persist an explicit transport even
// when importing a legacy startup file with implicit RAW settings.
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
	return json.Marshal(settings)
}

func decodeConnection(data []byte) (*node.VLESS, error) {
	if data == nil {
		return nil, nil
	}
	var settings node.VLESS
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&settings) != nil || settings.Users == nil || len(settings.Users) != 0 || settings.Transport.Type == "" || settings.Validate() != nil {
		return nil, node.ErrUnavailable
	}
	return &settings, nil
}

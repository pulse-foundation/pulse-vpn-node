package postgres

import (
	"bytes"
	"encoding/json"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

// Users are stored only in node_users. The file format remains RAW-only.
type storedEndpoints struct {
	SchemaVersion int         `json:"schemaVersion"`
	RawID         string      `json:"rawId"`
	Raw           *node.VLESS `json:"raw"`
	XHTTP         *node.XHTTP `json:"xhttp,omitempty"`
}

func encodeEndpoints(v *node.VLESS) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	raw := *v
	raw.XHTTP = nil
	raw.Users = []node.User{}
	return json.Marshal(storedEndpoints{SchemaVersion: node.EndpointsVersion, RawID: node.RawID, Raw: &raw, XHTTP: v.XHTTP})
}

func decodeEndpoints(data []byte) (*node.VLESS, error) {
	if data == nil {
		return nil, nil
	}
	var stored storedEndpoints
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&stored) != nil || stored.SchemaVersion != node.EndpointsVersion || stored.RawID != node.RawID || stored.Raw == nil || len(stored.Raw.Users) != 0 {
		return nil, node.ErrUnavailable
	}
	stored.Raw.XHTTP = stored.XHTTP
	if stored.Raw.Validate() != nil {
		return nil, node.ErrUnavailable
	}
	return stored.Raw, nil
}

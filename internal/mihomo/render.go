package mihomo

import (
	"encoding/json"
	"errors"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

const listenerPrefix = "pulse-vless-"

func listenerConfig(name, listen string, port int, reality node.Reality, users []map[string]string) map[string]any {
	return map[string]any{
		"name": name, "type": "vless", "listen": listen, "port": port, "users": users,
		"reality-config": map[string]any{
			"dest": reality.Destination, "private-key": reality.PrivateKey,
			// Only the configured internal REALITY target dial bypasses the allowlist.
			"proxy": "DIRECT", "short-id": reality.ShortIDs, "server-names": reality.ServerNames,
		},
	}
}

// render is deterministic and has no I/O. JSON is accepted by Mihomo's YAML reader.
func render(address, secret string, vpn *node.VLESS, name string) ([]byte, error) {
	listeners := []any{}
	rules := []string{}
	if vpn != nil {
		if err := vpn.Validate(); err != nil {
			return nil, err
		}
		transport := vpn.EffectiveTransport()
		users := make([]map[string]string, 0, len(vpn.Users))
		// Pooled parents can outlive a listener. Accept flows only from the
		// current activation, including after switching back to the same transport.
		for _, u := range vpn.Users {
			rules = append(rules, "AND,((IN-NAME,"+name+"),(IN-USER,"+u.Name+")),DIRECT")
			user := map[string]string{"username": u.Name, "uuid": u.UUID}
			if transport.Type == node.TransportRAW {
				user["flow"] = transport.Flow
			}
			users = append(users, user)
		}
		config := listenerConfig(name, vpn.Listen, vpn.Port, vpn.Reality, users)
		switch transport.Type {
		case node.TransportRAW:
		// Vision is configured per user.
		case node.TransportXHTTP:
			config["xhttp-config"] = map[string]string{"mode": transport.Mode, "path": transport.Path}
		default:
			return nil, errors.New("unsupported VLESS transport")
		}
		listeners = append(listeners, config)
	}
	rules = append(rules, "MATCH,REJECT")
	return json.Marshal(map[string]any{
		"mode": "rule", "log-level": "silent", "ipv6": false,
		"external-controller": address, "secret": secret,
		"allow-lan": false, "mixed-port": 0, "port": 0, "socks-port": 0,
		"redir-port": 0, "tproxy-port": 0,
		"dns":             map[string]any{"enable": false},
		"profile":         map[string]any{"store-selected": false, "store-fake-ip": false},
		"geo-auto-update": false, "find-process-mode": "off",
		"listeners": listeners, "rules": rules,
	})
}

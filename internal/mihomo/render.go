package mihomo

import (
	"encoding/json"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

const rawName = "pulse-vless"
const xhttpPrefix = "pulse-vless-xhttp-"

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
func render(address, secret string, vpn *node.VLESS, xhttpName string) ([]byte, error) {
	listeners := []any{}
	rules := []string{}
	if vpn != nil {
		if err := vpn.Validate(); err != nil {
			return nil, err
		}
		raw := make([]map[string]string, 0, len(vpn.Users))
		xhttp := make([]map[string]string, 0, len(vpn.Users))
		// Pooled XHTTP parents can outlive a listener. Only the current
		// activation and RAW may authorize flows for a valid identity.
		for _, u := range vpn.Users {
			if vpn.XHTTP == nil {
				rules = append(rules, "IN-USER,"+u.Name+",DIRECT")
			} else {
				rules = append(rules, "AND,((IN-NAME,"+rawName+"),(IN-USER,"+u.Name+")),DIRECT")
				if vpn.XHTTP.Enabled {
					rules = append(rules, "AND,((IN-NAME,"+xhttpName+"),(IN-USER,"+u.Name+")),DIRECT")
				}
			}
			raw = append(raw, map[string]string{"username": u.Name, "uuid": u.UUID, "flow": node.VisionFlow})
			xhttp = append(xhttp, map[string]string{"username": u.Name, "uuid": u.UUID})
		}
		listeners = append(listeners, listenerConfig(rawName, vpn.Listen, vpn.Port, vpn.Reality, raw))
		if x := vpn.XHTTP; x != nil && x.Enabled {
			config := listenerConfig(xhttpName, vpn.Listen, x.ListenPort, x.Reality, xhttp)
			config["xhttp-config"] = map[string]string{"mode": x.Transport.Mode, "path": x.Transport.Path}
			listeners = append(listeners, config)
		}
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

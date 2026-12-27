package mihomo

import (
	"encoding/json"
	"strconv"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

const listenerPrefix = "pulse-tcp-"

func userID(u node.User) string {
	if u.Activation == 0 {
		return u.Name
	}
	return u.Name + "." + strconv.FormatInt(u.Activation, 10)
}

func renderVLESS(vpn *node.TCP, name string) map[string]any {
	reality := vpn.VLESS.Reality
	transport := vpn.VLESS.Transport
	users := make([]map[string]string, 0, len(vpn.Users))
	for _, u := range vpn.Users {
		user := map[string]string{"username": userID(u), "uuid": u.UUID}
		if transport.Type == node.TransportRAW {
			user["flow"] = transport.Flow
		}
		users = append(users, user)
	}
	config := map[string]any{
		"name": name, "type": "vless", "listen": vpn.Listen, "port": vpn.Port, "users": users,
		"reality-config": map[string]any{
			"dest": reality.Destination, "private-key": reality.PrivateKey,
			"proxy": "DIRECT", "short-id": reality.ShortIDs, "server-names": reality.ServerNames,
		},
	}
	if transport.Type == node.TransportXHTTP {
		config["xhttp-config"] = map[string]string{"mode": transport.Mode, "path": transport.Path}
	}
	return config
}

func renderAnyTLS(vpn *node.TCP, name string, leaf tlsLeaf) map[string]any {
	users := make(map[string]string, len(vpn.Users))
	for _, u := range vpn.Users {
		users[userID(u)] = u.AnyTLSPassword
	}
	return map[string]any{"name": name, "type": "anytls", "listen": vpn.Listen, "port": vpn.Port, "users": users, "certificate": leaf.chain, "private-key": leaf.key}
}

// render is deterministic and has no I/O. JSON is accepted by Mihomo's YAML reader.
func render(address, secret string, vpn *node.TCP, name string, leaf tlsLeaf) ([]byte, error) {
	listeners := []any{}
	rules := []string{}
	if vpn != nil {
		if err := vpn.Validate(); err != nil {
			return nil, err
		}
		// Pooled parents can outlive a listener or a user activation.
		for _, u := range vpn.Users {
			rules = append(rules, "AND,((IN-NAME,"+name+"),(IN-USER,"+userID(u)+")),DIRECT")
		}
		if vpn.VLESS != nil {
			listeners = append(listeners, renderVLESS(vpn, name))
		} else {
			if leaf.chain == "" || leaf.key == "" {
				return nil, node.ErrInvalid
			}
			listeners = append(listeners, renderAnyTLS(vpn, name, leaf))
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

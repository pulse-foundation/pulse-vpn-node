package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func hyPassword() string {
	var secret [32]byte
	_, _ = rand.Read(secret[:])
	return base64.RawURLEncoding.EncodeToString(secret[:])
}

func hyState() (node.Hysteria2View, error) {
	var view node.Hysteria2View
	err := userAPI("GET", "hysteria2", nil, 200, &view)
	return view, err
}

func hySetup() error {
	if err := configureTransports(); err != nil {
		return err
	}
	state, err := hyState()
	if err != nil || state.Enabled || state.Ready || state.CACertificate != "" {
		return errors.New("initial HY2 state invalid")
	}
	ips, err := net.LookupIP("node")
	if err != nil || len(ips) != 1 {
		return errors.New("missing isolated node address")
	}
	ip := ips[0].String()
	first, err := fixtureUUID("client")
	if err != nil {
		return err
	}
	second, err := fixtureUUID("second")
	if err != nil {
		return err
	}
	password, other := hyPassword(), hyPassword()
	body := map[string]any{"enabled": true, "ip": ip, "expectedRevision": state.Revision}
	if err = userAPI("PUT", "hysteria2", body, 409, nil); err != nil {
		return err
	}
	body["credentials"] = []node.Hysteria2Credential{{Name: "local-test", UUID: first, Password: password}, {Name: "second-test", UUID: second, Password: other}}
	var op userOperation
	if err = userAPI("PUT", "hysteria2", body, 202, &op); err != nil {
		return err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return err
	}
	state, err = hyState()
	if err != nil || !state.Enabled || !state.Ready || state.IP != ip || state.Version != "v2.14.1" || state.Revision != op.Revision || state.AppliedRevision != op.Revision {
		return errors.New("HY2 descriptor unavailable")
	}
	ca, _ := pem.Decode([]byte(state.CACertificate))
	if ca == nil {
		return errors.New("missing HY2 trust anchor")
	}
	fingerprint := sha256.Sum256(ca.Bytes)
	for name, secret := range map[string]string{"hy-first": password, "hy-second": password, "hy-idle": password, "hy-other": other, "hy-db": other, "hy-new": hyPassword(), "hy-wrong": password} {
		cfg, _, err := fixtureClient("client")
		if err != nil {
			return err
		}
		pin := hex.EncodeToString(fingerprint[:])
		if name == "hy-wrong" {
			pin = randomHex(32)
		}
		cfg["proxies"] = []any{map[string]any{"type": "hysteria2", "name": "vpn", "server": "node", "port": 8443, "password": secret, "udp": true, "fingerprint": pin, "name-cert-verify": ip}}
		if err = writeJSON(name+".json", cfg); err != nil {
			return err
		}
	}
	return nil
}

func hyTraffic(name string, minimum int) (trafficBytes, error) {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		view, err := trafficRead()
		if err != nil {
			return trafficBytes{}, err
		}
		for _, u := range view.Users {
			if u.Name != name || u.Hysteria2 == nil || u.Hysteria2.Online < minimum {
				continue
			}
			up, err := decimalCounter(u.Hysteria2.Upload)
			if err != nil {
				return trafficBytes{}, err
			}
			down, err := decimalCounter(u.Hysteria2.Download)
			if err != nil {
				return trafficBytes{}, err
			}
			total := trafficTotals(view)[name]
			if total.Upload < up || total.Download < down {
				return trafficBytes{}, errors.New("HY2 not included in lifetime totals")
			}
			if up > 0 && down > 0 {
				return trafficBytes{up, down}, nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return trafficBytes{}, errors.New("missing HY2 traffic or sessions")
}

func hyLive() error {
	raw, err := openSessions("client:7890")
	if err != nil {
		return err
	}
	defer raw.close()
	other, err := openSessions("hy-other:7890")
	if err != nil {
		return err
	}
	defer other.close()
	var sessions []*liveSessions
	for _, name := range []string{"hy-first", "hy-second", "hy-idle"} {
		s, err := openSessions(name + ":7890")
		if err != nil {
			return err
		}
		defer s.close()
		sessions = append(sessions, s)
	}
	if err = expectRejected("hy-wrong:7890"); err != nil {
		return err
	}
	if _, err = hyTraffic("local-test", 3); err != nil {
		return err
	}
	if err = mutateUser("local-test", false, ""); err != nil {
		return err
	}
	for _, s := range sessions {
		if err = s.udp.revoked(); err != nil {
			return err
		}
		if err = s.tcp.revoked(); err != nil {
			return err
		}
	}
	if err = expectRejected("hy-first:7890"); err != nil {
		return err
	}
	if err = other.echo(); err != nil {
		return err
	}
	if err = mutateUser("local-test", true, ""); err != nil {
		return err
	}
	fresh, err := openSessions("hy-first:7890")
	if err != nil {
		return err
	}
	defer fresh.close()
	uuid, err := fixtureUUID("bad-uuid")
	if err != nil {
		return err
	}
	_, proxy, err := fixtureClient("hy-new")
	if err != nil {
		return err
	}
	state, err := hyState()
	if err != nil {
		return err
	}
	var op userOperation
	if err = userAPI("POST", "users/local-test/rotate", map[string]any{"expectedRevision": state.Revision, "uuid": uuid, "hysteria2Password": proxy["password"]}, 202, &op); err != nil {
		return err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return err
	}
	if err = fresh.udp.revoked(); err != nil {
		return err
	}
	if err = expectRejected("hy-first:7890"); err != nil {
		return err
	}
	next, err := openSessions("hy-new:7890")
	if err != nil {
		return err
	}
	defer next.close()
	if err = setTransport(xhttp); err != nil {
		return err
	}
	x, err := openSessions("xhttp-rotated:7890")
	if err != nil {
		return err
	}
	defer x.close()
	if err = next.echo(); err != nil {
		return err
	}
	fmt.Println("PASS: RAW and XHTTP with HY2, independent TLS, three QUIC sessions, revocation, re-enable and rotation")
	state, err = hyState()
	if err != nil {
		return err
	}
	deadline := time.Now().UTC().Add(8 * time.Second)
	if err = userAPI("PUT", "users/local-test", map[string]any{"expectedRevision": state.Revision, "enabled": true, "accessPolicy": map[string]any{"revision": 1, "expiresAt": deadline, "renew": false}}, 202, &op); err != nil {
		return err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return err
	}
	if err = coordinate("database outage"); err != nil {
		return err
	}
	if err = expectRejected("hy-db:7890"); err != nil {
		return err
	}
	if err = other.echo(); err != nil {
		return err
	}
	if wait := time.Until(deadline); wait > 0 {
		timer := time.NewTimer(wait)
		<-timer.C
	}
	if err = next.udp.revoked(); err != nil {
		return err
	}
	if err = next.tcp.revoked(); err != nil {
		return err
	}
	if err = coordinate("database recovery"); err != nil {
		return err
	}
	if err = expectRejected("hy-new:7890"); err != nil {
		return err
	}
	if err = other.echo(); err != nil {
		return err
	}
	if _, err = hyTraffic("second-test", 1); err != nil {
		return err
	}
	fmt.Println("PASS: HY2 expiry across SQL outage, other user retained, traffic collection recovered")
	return nil
}

func hyPersist() error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		state, err := hyState()
		if err == nil && state.Ready && state.Revision == state.AppliedRevision {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := expectRejected("hy-new:7890"); err != nil {
		return err
	}
	if err := expectRejected("hy-first:7890"); err != nil {
		return err
	}
	other, err := openSessions("hy-other:7890")
	if err != nil {
		return errors.New("HY2 control user failed after restart")
	}
	defer other.close()
	x, err := openSessions("xhttp-second:7890")
	if err != nil {
		return errors.New("XHTTP control user unavailable")
	}
	defer x.close()
	if _, err = hyTraffic("second-test", 1); err != nil {
		return err
	}
	fmt.Println("PASS: both listeners, CA, revoked credentials and traffic persist across restart")
	return nil
}

func hyDisable() error {
	before, err := hyTraffic("second-test", 1)
	if err != nil {
		return err
	}
	state, err := hyState()
	if err != nil {
		return err
	}
	var op userOperation
	if err = userAPI("PUT", "hysteria2", map[string]any{"enabled": false, "expectedRevision": state.Revision}, 202, &op); err != nil {
		return err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return err
	}
	off, err := hyState()
	if err != nil || off.Ready || off.Enabled || off.CACertificate != state.CACertificate {
		return errors.New("disable lost CA or kept listener")
	}
	view, err := trafficRead()
	if err != nil {
		return err
	}
	var preserved bool
	for _, u := range view.Users {
		if u.Name != "second-test" || u.Hysteria2 == nil {
			continue
		}
		up, _ := decimalCounter(u.Hysteria2.Upload)
		down, _ := decimalCounter(u.Hysteria2.Download)
		preserved = u.Hysteria2.Online == 0 && up >= before.Upload && down >= before.Download
	}
	if !preserved {
		return errors.New("disabled HY2 did not retain historical totals with zero sessions")
	}
	if err = expectRejected("hy-other:7890"); err != nil {
		return err
	}
	x, err := openSessions("xhttp-second:7890")
	if err != nil {
		return errors.New("XHTTP control user unavailable")
	}
	defer x.close()
	fmt.Println("PASS: disabled HY2 while preserving VLESS and CA")
	return nil
}

// VLESS and HY2 poll independently. A read between SQL commit and session
// publication can temporarily omit the HY2 breakdown, even with stable totals.
func stableHysteria2Traffic() (trafficSnapshot, error) {
	return stableTrafficWhen(func(s trafficSnapshot) bool {
		for _, u := range s.Users {
			if u.Hysteria2 == nil {
				return false
			}
		}
		return len(s.Users) == 2
	})
}

func hyMihomoCrash() error {
	control, err := openSessions("hy-other:7890")
	if err != nil {
		return err
	}
	defer control.close()
	before, err := stableHysteria2Traffic()
	if err != nil {
		return err
	}
	if err = coordinate("mihomo crash"); err != nil {
		return err
	}
	if err = control.echo(); err != nil {
		return errors.New("Mihomo crash interrupted active HY2")
	}
	state, err := hyState()
	if err != nil || !state.Ready {
		return errors.New("HY2 management unavailable after Mihomo crash")
	}
	if err = coordinate("mihomo recovery"); err != nil {
		return err
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		view, err := connectionState()
		if err == nil && view.Connection != nil && view.AppliedRevision == view.Revision {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("Mihomo did not apply fresh desired state")
		}
		if err = control.echo(); err != nil {
			return errors.New("HY2 session failed during recovery")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err = control.echo(); err != nil {
		return errors.New("HY2 session lost during VLESS replacement")
	}
	if err = expectRejected("xhttp-rotated:7890"); err != nil {
		return err
	}
	x, err := openTrafficTCP("xhttp-second:7890")
	if err != nil {
		return err
	}
	defer x.conn.Close()
	after, err := stableHysteria2Traffic()
	if err != nil {
		return err
	}
	if before.AccountingEpoch != after.AccountingEpoch {
		return errors.New("Mihomo restart changed accounting epoch")
	}
	// Only the HY2 control exchanges account for new bytes before
	// the new VLESS stream sends a payload. Its original totals survive.
	for _, name := range []string{"local-test", "second-test"} {
		var old, current trafficUser
		for _, u := range before.Users {
			if u.Name == name {
				old = u
			}
		}
		for _, u := range after.Users {
			if u.Name == name {
				current = u
			}
		}
		if old.Hysteria2 == nil || current.Hysteria2 == nil {
			return errors.New("HY2 accounting unavailable after Mihomo crash")
		}
		up, _ := decimalCounter(old.Hysteria2.Upload)
		down, _ := decimalCounter(old.Hysteria2.Download)
		nextUp, _ := decimalCounter(current.Hysteria2.Upload)
		nextDown, _ := decimalCounter(current.Hysteria2.Download)
		oldTotals, nowTotals := trafficTotals(before)[name], trafficTotals(after)[name]
		if nowTotals.Upload+up != oldTotals.Upload+nextUp || nowTotals.Download+down != oldTotals.Download+nextDown {
			return errors.New("Mihomo restart recounted old traffic")
		}
	}
	if err = trafficTCP(x, 4096, 8192); err != nil {
		return err
	}
	final, err := stableHysteria2Traffic()
	if err != nil {
		return err
	}
	if err = trafficDelta(after, final, "second-test", 4104, 8192); err != nil {
		return err
	}
	if err = control.echo(); err != nil {
		return err
	}
	fmt.Println("PASS: Mihomo crash retained HY2 TCP/UDP and API, rejected stale VLESS and counted only new traffic")
	return nil
}

func hyLegacyPort() error {
	snap, err := userSnapshot()
	if err != nil {
		return err
	}
	if err = awaitRevision(snap.Revision); err != nil {
		return err
	}
	if err = setTransport(xhttp); err != nil {
		return errors.New("legacy VLESS port rejected during conversion")
	}
	if err = setTransport(node.TransportInput{Type: "raw"}); err != nil {
		return err
	}
	return hySetup()
}

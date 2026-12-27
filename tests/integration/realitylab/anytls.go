package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func anyTLSSetup() error {
	if err := hySetup(); err != nil {
		return err
	}
	state, err := hyState()
	if err != nil {
		return err
	}
	first, err := fixtureUUID("client")
	if err != nil {
		return err
	}
	second, err := fixtureUUID("second")
	if err != nil {
		return err
	}
	a, b := hyPassword(), hyPassword()
	change := node.TCPChange{Protocol: "anytls", ExpectedRevision: state.Revision, IP: state.IP, ListenPort: 8443}
	if err = userAPI("PUT", "connection/tcp", change, 409, nil); err != nil {
		return err
	}
	change.Credentials = []node.AnyTLSCredential{{Name: "local-test", UUID: first, Password: a}, {Name: "second-test", UUID: second, Password: b}}
	view, err := changeTCP(change)
	if err != nil {
		return err
	}
	if view.TLS == nil || view.TLS.IP != state.IP || view.TLS.CACertificate == state.CACertificate || view.Reality != nil || view.Transport != nil {
		return errors.New("invalid or shared TCP trust")
	}
	if err = writeJSON("anytls.json", view); err != nil {
		return err
	}
	ca, _ := pem.Decode([]byte(view.TLS.CACertificate))
	if ca == nil {
		return errors.New("missing TCP anchor")
	}
	pin := sha256.Sum256(ca.Bytes)
	for name, password := range map[string]string{"any-first": a, "any-reenabled": a, "any-other": b, "any-new": hyPassword(), "any-wrong-ca": a, "any-wrong-ip": a} {
		config, _, err := fixtureClient("client")
		if err != nil {
			return err
		}
		proxy := map[string]any{"name": "vpn", "type": "anytls", "server": "node", "port": 8443, "udp": true, "password": password, "fingerprint": hex.EncodeToString(pin[:]), "name-cert-verify": state.IP, "sni": state.IP}
		switch name {
		case "any-first":
			proxy["server"] = "probe"
		case "any-wrong-ca":
			proxy["fingerprint"] = randomHex(32)
		case "any-wrong-ip":
			proxy["name-cert-verify"] = "192.0.2.1"
		}
		config["proxies"] = []any{proxy}
		if err = writeJSON(name+".json", config); err != nil {
			return err
		}
	}
	return nil
}

func changeTCP(change node.TCPChange) (*node.Connection, error) {
	var op userOperation
	if err := userAPI("PUT", "connection/tcp", change, 202, &op); err != nil {
		return nil, err
	}
	if err := awaitRevision(op.Revision); err != nil {
		return nil, err
	}
	view, err := connectionState()
	if err != nil || view.Revision != op.Revision || view.AppliedRevision != op.Revision || view.Connection == nil || view.Connection.Protocol != change.Protocol || !reflect.DeepEqual(view.Connection, view.DesiredConnection) {
		return nil, errors.New("TCP application unverified")
	}
	return view.Connection, nil
}

func anyTLSLive() error {
	hy, err := openSessions("hy-other:7890")
	if err != nil {
		return err
	}
	defer hy.close()
	for _, name := range []string{"client", "any-wrong-ca", "any-wrong-ip"} {
		if err = expectRejected(name + ":7890"); err != nil {
			return err
		}
	}
	before, err := trafficRead()
	if err != nil {
		return err
	}
	sent, stop, err := singleParent()
	if err != nil {
		return err
	}
	defer stop()
	a, err := openTCP("any-first:7890")
	if err != nil {
		return err
	}
	defer a.conn.Close()
	if err = a.echo(); err != nil {
		return err
	}
	b, err := openSessions("any-other:7890")
	if err != nil {
		return err
	}
	defer b.close()
	if _, err = waitAccounted("local-test", trafficTotals(before)["local-test"]); err != nil {
		return err
	}
	if err = mutateUser("local-test", false, ""); err != nil {
		return err
	}
	if err = a.revoked(); err != nil {
		return err
	}
	if err = mutateUser("local-test", true, ""); err != nil {
		return err
	}
	if err = b.echo(); err != nil {
		return fmt.Errorf("AnyTLS B continuity: %w", err)
	}
	beforeAttempt := sent.Load()
	if err = expectRejected("any-first:7890"); err != nil {
		return err
	}
	if sent.Load() <= beforeAttempt {
		return errors.New("no new traffic on original AnyTLS parent")
	}
	fmt.Println("PASS: original AnyTLS parent denied after reactivation; unrelated user survived")
	fresh, err := openSessions("any-reenabled:7890")
	if err != nil {
		return err
	}
	defer fresh.close()
	uuid, err := fixtureUUID("bad-uuid")
	if err != nil {
		return err
	}
	_, proxy, err := fixtureClient("any-new")
	if err != nil {
		return err
	}
	_, hyProxy, err := fixtureClient("hy-new")
	if err != nil {
		return err
	}
	view, err := connectionState()
	if err != nil {
		return err
	}
	body := map[string]any{"expectedRevision": view.Revision, "uuid": uuid, "anytlsPassword": proxy["password"], "hysteria2Password": hyProxy["password"]}
	var op userOperation
	if err = userAPI("POST", "users/local-test/rotate", body, 202, &op); err != nil {
		return err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return err
	}
	if err = fresh.revoked(); err != nil {
		return err
	}
	if err = expectRejected("any-reenabled:7890"); err != nil {
		return err
	}
	if err = b.echo(); err != nil {
		return fmt.Errorf("AnyTLS B continuity: %w", err)
	}
	if err = hy.echo(); err != nil {
		return fmt.Errorf("HY2 continuity: %w", err)
	}
	fmt.Println("PASS: rotation complete")
	next, err := openSessions("any-new:7890")
	if err != nil {
		return err
	}
	defer next.close()
	client, err := proxyClient("any-new:7890")
	if err != nil {
		return err
	}
	if err = transfer(client, "https"); err != nil {
		return err
	}
	fmt.Println("PASS: verified new AnyTLS profile")
	back, err := changeTCP(node.TCPChange{Protocol: "vless", ExpectedRevision: op.Revision, ListenPort: 8443, Transport: &xhttp})
	if err != nil {
		return err
	}
	if err = next.revoked(); err != nil {
		return err
	}
	if err = expectRejected("any-new:7890"); err != nil {
		return err
	}
	if err = hy.echo(); err != nil {
		return fmt.Errorf("HY2 continuity: %w", err)
	}
	x, err := openSessions("xhttp-rotated:7890")
	if err != nil {
		return err
	}
	defer x.close()
	if back.Transport == nil || back.Transport.Type != "xhttp" {
		return errors.New("missing XHTTP after return")
	}
	fmt.Println("PASS: returned to XHTTP")
	returned, err := changeTCP(node.TCPChange{Protocol: "anytls", ExpectedRevision: op.Revision + 1, ListenPort: 8443, IP: view.Connection.TLS.IP})
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(returned, view.Connection) {
		return errors.New("TCP trust changed on reactivation")
	}
	if err = x.revoked(); err != nil {
		return err
	}
	if err = hy.echo(); err != nil {
		return fmt.Errorf("HY2 continuity: %w", err)
	}
	reality := back.Reality
	raw := node.TransportInput{Type: "raw"}
	back, err = changeTCP(node.TCPChange{Protocol: "vless", ExpectedRevision: op.Revision + 2, ListenPort: 8443, Transport: &raw})
	if err != nil {
		return err
	}
	if back.Transport == nil || back.Transport.Type != "raw" || !reflect.DeepEqual(back.Reality, reality) {
		return errors.New("missing retained RAW settings")
	}
	rawSession, err := openSessions("second:7890")
	if err != nil {
		return err
	}
	defer rawSession.close()
	if err = hy.echo(); err != nil {
		return fmt.Errorf("HY2 continuity: %w", err)
	}
	returned, err = changeTCP(node.TCPChange{Protocol: "anytls", ExpectedRevision: op.Revision + 3, ListenPort: 8443, IP: view.Connection.TLS.IP})
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(returned, view.Connection) {
		return errors.New("TCP trust changed after RAW")
	}
	if err = rawSession.revoked(); err != nil {
		return err
	}
	if err = hy.echo(); err != nil {
		return fmt.Errorf("HY2 continuity: %w", err)
	}
	fmt.Println("PASS: AnyTLS, TCP/UDP revocation, rotation, trust checks and uninterrupted HY2 across XHTTP and RAW replacement")
	return nil
}

func anyTLSPersist() error {
	// Managed readiness can precede the reload of the SQL listener after a crash.
	deadline := time.Now().Add(30 * time.Second)
	for {
		view, err := connectionState()
		if err == nil && view.Connection != nil && view.Connection.TLS != nil && view.Revision == view.AppliedRevision && reflect.DeepEqual(view.Connection, view.DesiredConnection) {
			hy, err := hyState()
			if err == nil && hy.Ready && hy.Revision == view.Revision {
				break
			}
		}
		if time.Now().After(deadline) {
			return errors.New("missing verified AnyTLS or HY2 after restart")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := expectRejected("any-reenabled:7890"); err != nil {
		return err
	}
	for _, name := range []string{"any-new", "any-other", "hy-other"} {
		session, err := openSessions(name + ":7890")
		if err != nil {
			return fmt.Errorf("new session for %s: %w", name, err)
		}
		session.close()
	}
	fmt.Println("PASS: AnyTLS and HY2 credentials and trust retained")
	return nil
}

// The first client reaches the node only through this single-use TCP relay.
// Closing the accept socket makes a fresh authentication impossible. Counting
// forwarded bytes proves the post-reactivation request reached the old parent.
func singleParent() (*atomic.Int64, func(), error) {
	listener, err := net.Listen("tcp", ":8443")
	if err != nil {
		return nil, nil, err
	}
	sent := new(atomic.Int64)
	done := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		client, err := listener.Accept()
		listener.Close()
		if err != nil {
			return
		}
		defer client.Close()
		upstream, err := net.DialTimeout("tcp", "node:8443", 3*time.Second)
		if err != nil {
			return
		}
		defer upstream.Close()
		finished := make(chan struct{}, 2)
		go func() { io.Copy(client, upstream); finished <- struct{}{} }()
		go func() { io.Copy(countedWriter{upstream, sent}, client); finished <- struct{}{} }()
		select {
		case <-stop:
		case <-finished:
			finished <- struct{}{}
		}
		client.Close()
		upstream.Close()
		<-finished
		<-finished
	}()
	return sent, func() { close(stop); listener.Close(); <-done }, nil
}

type countedWriter struct {
	io.Writer
	sent *atomic.Int64
}

func (w countedWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.sent.Add(int64(n))
	return n, err
}

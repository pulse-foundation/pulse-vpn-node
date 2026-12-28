package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

var xhttp = node.TransportInput{Type: "xhttp", Mode: "auto", Path: "/test/"}

func connectionState() (node.ConnectionView, error) {
	var view node.ConnectionView
	err := userAPI("GET", "connection", nil, 200, &view)
	return view, err
}

func setTransport(transport node.TransportInput) error {
	before, err := connectionState()
	if err != nil || before.Connection == nil || before.Revision != before.AppliedRevision {
		return errors.New("missing initial connection")
	}
	body := node.TransportChange{ExpectedRevision: before.Revision, Transport: transport}
	var op userOperation
	if err = userAPI("PUT", "connection/transport", body, 202, &op); err != nil {
		return err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return err
	}
	after, err := connectionState()
	if err != nil {
		return err
	}
	expected := *before.Connection
	settings, err := transport.Settings()
	expected.Transport = &settings
	if err != nil || after.SchemaVersion != 1 || after.Revision != op.Revision || after.AppliedRevision != op.Revision ||
		!reflect.DeepEqual(&expected, after.Connection) || !reflect.DeepEqual(after.Connection, after.DesiredConnection) {
		return errors.New("change altered connection identity, transport or revision")
	}
	return nil
}

func configureTransports() error {
	if err := probe(); err != nil {
		return err
	}
	uuid, err := fixtureUUID("second")
	if err != nil {
		return err
	}
	if err = mutateUser("second-test", true, uuid); err != nil {
		return err
	}
	view, err := connectionState()
	if err != nil || view.Connection == nil || view.Connection.Transport.Type != "raw" {
		return errors.New("expected initial RAW")
	}
	if err = writeJSON("transport.json", view.Connection); err != nil {
		return err
	}
	return writeXHTTPClients(view.Connection)
}

func writeXHTTPClients(connection *node.Connection) error {
	for name, source := range map[string]string{"xhttp": "client", "xhttp-second": "second", "xhttp-rotated": "bad-uuid"} {
		config, proxy, err := fixtureClient(source)
		if err != nil {
			return err
		}
		delete(proxy, "flow")
		proxy["network"] = "xhttp"
		proxy["port"] = connection.ListenPort
		proxy["xhttp-opts"] = map[string]any{"path": xhttp.Path, "mode": xhttp.Mode, "reuse-settings": map[string]int{"max-connections": 1}}
		proxy["reality-opts"] = map[string]any{"public-key": connection.Reality.PublicKey, "short-id": connection.Reality.ShortIDs[0], "support-x25519mlkem768": false}
		if err = writeJSON(name+".json", config); err != nil {
			return err
		}
	}
	return nil
}

func transportTraffic() error {
	type pair struct {
		tcp *tcpSession
		udp *udpSession
	}
	sessions := map[string]pair{}
	for _, name := range []string{"xhttp", "xhttp-second"} {
		tcp, err := openTrafficTCP(name + ":7890")
		if err != nil {
			return err
		}
		defer tcp.conn.Close()
		udp, err := openUDP(name + ":7890")
		if err != nil {
			return err
		}
		defer udp.close()
		sessions[name] = pair{tcp, udp}
	}
	before, err := stableTraffic()
	if err != nil {
		return err
	}
	for _, tc := range []struct {
		name, xhttp string
		up, down    int
	}{
		{"local-test", "xhttp", 4096, 16384},
		{"second-test", "xhttp-second", 16384, 4096},
	} {
		s := sessions[tc.xhttp]
		if err = trafficTCP(s.tcp, tc.up, tc.down); err != nil {
			return err
		}
		if err = trafficUDP(s.udp, 1024, 256); err != nil {
			return err
		}
		after, err := stableTraffic()
		if err != nil {
			return err
		}
		if err = trafficDelta(before, after, tc.name, uint64(tc.up+8+1024), uint64(tc.down+256)); err != nil {
			return err
		}
		before = after
	}
	if err = coordinate("database outage"); err != nil {
		return err
	}
	if err = userAPI("GET", "traffic", nil, 503, nil); err != nil {
		return err
	}
	s := sessions["xhttp"]
	if err = trafficTCP(s.tcp, 8192, 32768); err != nil {
		return err
	}
	if err = trafficUDP(s.udp, 512, 128); err != nil {
		return err
	}
	if err = coordinate("database recovery"); err != nil {
		return err
	}
	after, err := stableTraffic()
	if err != nil {
		return err
	}
	if err = trafficDelta(before, after, "local-test", 8200+512, 32768+128); err != nil {
		return err
	}
	fmt.Println("PASS: exact asymmetric payload deltas over XHTTP, no double count after SQL outage")
	if os.Getenv("TRAFFIC_PROBE_FLOWS") != "" {
		return trafficAccuracy("xhttp")
	}
	return nil
}

func liveTransports() error {
	raw, err := openSessions("client:7890")
	if err != nil {
		return err
	}
	defer raw.close()
	before, err := waitAccounted("local-test", trafficBytes{})
	if err != nil {
		return err
	}
	if err = setTransport(xhttp); err != nil {
		return err
	}
	if err = raw.revoked(); err != nil {
		return err
	}
	if err = expectRejected("client:7890"); err != nil {
		return err
	}
	if err = transportTraffic(); err != nil {
		return err
	}
	first, err := openSessions("xhttp:7890")
	if err != nil {
		return err
	}
	defer first.close()
	second, err := openSessions("xhttp-second:7890")
	if err != nil {
		return err
	}
	defer second.close()
	if _, err = waitAccounted("local-test", before); err != nil {
		return err
	}
	uuid, err := fixtureUUID("bad-uuid")
	if err != nil {
		return err
	}
	if err = lifecycleMutation("POST", "users/second-test/rotate", uuid); err != nil {
		return err
	}
	if err = second.revoked(); err != nil {
		return err
	}
	if err = expectRejected("xhttp-second:7890"); err != nil {
		return err
	}
	if err = first.echo(); err != nil {
		return err
	}
	rotated, err := openSessions("xhttp-rotated:7890")
	if err != nil {
		return err
	}
	defer rotated.close()
	fmt.Println("PASS: RAW to XHTTP on the same socket address; rotation revoked TCP and UDP and preserved the other user")
	if err = setTransport(node.TransportInput{Type: "raw"}); err != nil {
		return err
	}
	for _, session := range []*liveSessions{first, rotated} {
		if err = session.revoked(); err != nil {
			return err
		}
	}
	if err = expectRejected("xhttp:7890"); err != nil {
		return err
	}
	if err = probe(); err != nil {
		return err
	}
	if err = expectRejected("second:7890"); err != nil {
		return err
	}
	fresh, err := openSessions("bad-uuid:7890")
	if err != nil {
		return err
	}
	defer fresh.close()
	if err = lifecycleMutation("DELETE", "users/second-test", ""); err != nil {
		return err
	}
	if err = fresh.revoked(); err != nil {
		return err
	}
	if err = expectRejected("bad-uuid:7890"); err != nil {
		return err
	}
	fmt.Println("PASS: XHTTP to RAW closed prior TCP/UDP flows, preserved rotated UUID and revoked deletion")
	baseline, err := stableTraffic()
	if err != nil {
		return err
	}
	data, err := json.Marshal(baseline)
	if err != nil {
		return errors.New("invalid restart baseline")
	}
	return os.WriteFile("/traffic-baseline/transport.json", data, 0600)
}

func persistedTransport() error {
	snapshot, err := userSnapshot()
	if err != nil {
		return err
	}
	if err = awaitRevision(snapshot.Revision); err != nil {
		return err
	}
	data, err := os.ReadFile("/traffic-baseline/transport.json")
	var baseline trafficSnapshot
	if err != nil || json.Unmarshal(data, &baseline) != nil {
		return errors.New("cannot read traffic baseline")
	}
	after, err := stableTraffic()
	if err != nil || !sameTraffic(baseline, after) || baseline.AccountingEpoch != after.AccountingEpoch {
		return errors.New("restart changed totals")
	}
	var saved node.Connection
	data, err = os.ReadFile(filepath.Join(fixtureDir, "transport.json"))
	if err != nil || json.Unmarshal(data, &saved) != nil {
		return errors.New("cannot read original descriptor")
	}
	view, err := connectionState()
	if err != nil || view.Revision != view.AppliedRevision || !reflect.DeepEqual(&saved, view.Connection) {
		return errors.New("restart changed original RAW settings")
	}
	if err = expectRejected("bad-uuid:7890"); err != nil {
		return err
	}
	return probe()
}

func probeXHTTP() error {
	view, err := connectionState()
	if err != nil || view.Connection == nil || view.Connection.Transport.Type != "xhttp" || view.AppliedRevision != view.Revision {
		return errors.New("missing applied XHTTP")
	}
	if err = expectRejected("client:7890"); err != nil {
		return err
	}
	session, err := openSessions("xhttp:7890")
	if err != nil {
		return err
	}
	defer session.close()
	if _, err = waitAccounted("local-test", trafficBytes{}); err != nil {
		return err
	}
	fmt.Println("PASS: direct XHTTP creation, TCP and XUDP traffic on the original port")
	return nil
}

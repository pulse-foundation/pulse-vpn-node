package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func endpointView() (node.EndpointsView, error) {
	var view node.EndpointsView
	err := userAPI("GET", "connection/endpoints", nil, 200, &view)
	return view, err
}

func setXHTTP(enabled bool) (node.EndpointsView, error) {
	view, err := endpointView()
	if err != nil {
		return view, err
	}
	body := node.XHTTPChange{ExpectedRevision: view.Revision, Enabled: enabled, ListenPort: 8444, Transport: node.XHTTPTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}}
	var op userOperation
	if err = userAPI("PUT", "connection/endpoints/xhttp", body, 202, &op); err != nil {
		return view, err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return view, err
	}
	view, err = endpointView()
	if err != nil {
		return view, err
	}
	if view.SchemaVersion != 1 || view.Revision != op.Revision || view.AppliedRevision != op.Revision || len(view.Endpoints) != 2 || view.Endpoints[0].ID != "raw" || !view.Endpoints[0].Enabled || view.Endpoints[1].ID != "xhttp" || view.Endpoints[1].Enabled != enabled {
		return view, errors.New("endpoint revision or state mismatch")
	}
	return view, nil
}

func configureEndpoints() error {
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
	before, err := endpointView()
	if err != nil || len(before.Endpoints) != 1 {
		return errors.New("expected only RAW at startup")
	}
	view, err := setXHTTP(true)
	if err != nil {
		return err
	}
	x := view.Endpoints[1]
	raw := view.Endpoints[0]
	if !reflect.DeepEqual(before.Endpoints[0], raw) || raw.Reality.PublicKey == x.Reality.PublicKey || raw.Reality.ShortIDs[0] == x.Reality.ShortIDs[0] || x.Transport.Flow != "" {
		return errors.New("endpoint credentials or transport mismatch")
	}
	if err = writeJSON("endpoints.json", view.Endpoints); err != nil {
		return err
	}
	for name, source := range map[string]string{"xhttp": "client", "xhttp-second": "second", "xhttp-rotated": "bad-uuid"} {
		config, proxy, err := fixtureClient(source)
		if err != nil {
			return err
		}
		delete(proxy, "flow")
		proxy["network"] = "xhttp"
		proxy["port"] = x.ListenPort
		proxy["xhttp-opts"] = map[string]any{"path": x.Transport.Path, "mode": x.Transport.Mode, "reuse-settings": map[string]int{"max-connections": 1}}
		proxy["reality-opts"] = map[string]any{"public-key": x.Reality.PublicKey, "short-id": x.Reality.ShortIDs[0], "support-x25519mlkem768": false}
		if err = writeJSON(name+".json", config); err != nil {
			return err
		}
	}
	return nil
}

func checkEndpoints() error {
	raw, err := os.ReadFile(filepath.Join(fixtureDir, "endpoints.json"))
	var saved []node.Endpoint
	if err != nil || json.Unmarshal(raw, &saved) != nil {
		return errors.New("saved endpoint descriptors unavailable")
	}
	view, err := endpointView()
	if err != nil || view.Revision != view.AppliedRevision || !reflect.DeepEqual(saved, view.Endpoints) {
		return errors.New("endpoint configuration lost across re-enable or restart")
	}
	return nil
}

func endpointsTraffic() error {
	type pair struct {
		tcp *tcpSession
		udp *udpSession
	}
	sessions := map[string]pair{}
	for _, name := range []string{"client", "xhttp", "second", "xhttp-second"} {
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
		name, raw, xhttp string
		up, down         int
	}{
		{"local-test", "client", "xhttp", 4096, 16384},
		{"second-test", "second", "xhttp-second", 16384, 4096},
	} {
		for _, name := range []string{tc.raw, tc.xhttp} {
			s := sessions[name]
			if err = trafficTCP(s.tcp, tc.up, tc.down); err != nil {
				return err
			}
			if err = trafficUDP(s.udp, 1024, 256); err != nil {
				return err
			}
		}
		after, err := stableTraffic()
		if err != nil {
			return err
		}
		if err = trafficDelta(before, after, tc.name, uint64(2*(tc.up+8+1024)), uint64(2*(tc.down+256))); err != nil {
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
	for _, name := range []string{"client", "xhttp"} {
		s := sessions[name]
		if err = trafficTCP(s.tcp, 8192, 32768); err != nil {
			return err
		}
		if err = trafficUDP(s.udp, 512, 128); err != nil {
			return err
		}
	}
	if err = coordinate("database recovery"); err != nil {
		return err
	}
	after, err := stableTraffic()
	if err != nil {
		return err
	}
	if err = trafficDelta(before, after, "local-test", 2*(8200+512), 2*(32768+128)); err != nil {
		return err
	}
	fmt.Println("PASS: exact asymmetric payload deltas over both endpoints, no double count after SQL outage")
	return nil
}

func liveEndpoints() error {
	if err := endpointsTraffic(); err != nil {
		return err
	}
	sessions := map[string]*liveSessions{}
	for _, name := range []string{"client", "second", "xhttp", "xhttp-second"} {
		s, err := openSessions(name + ":7890")
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		defer s.close()
		sessions[name] = s
	}
	for _, s := range sessions {
		if err := s.echo(); err != nil {
			return err
		}
	}
	for _, name := range []string{"local-test", "second-test"} {
		if _, err := waitAccounted(name, trafficBytes{}); err != nil {
			return err
		}
	}
	fmt.Println("PASS: simultaneous RAW and XHTTP TCP/XUDP for both users with independent REALITY keys")
	uuid, err := fixtureUUID("bad-uuid")
	if err != nil {
		return err
	}
	if err = lifecycleMutation("POST", "users/second-test/rotate", uuid); err != nil {
		return err
	}
	for _, name := range []string{"second", "xhttp-second"} {
		if err = sessions[name].revoked(); err != nil {
			return err
		}
		if err = expectRejected(name + ":7890"); err != nil {
			return err
		}
	}
	for _, name := range []string{"client", "xhttp"} {
		if err = sessions[name].echo(); err != nil {
			return err
		}
	}
	for _, name := range []string{"bad-uuid", "xhttp-rotated"} {
		s, err := openSessions(name + ":7890")
		if err != nil {
			return err
		}
		defer s.close()
		sessions[name] = s
	}
	fmt.Println("PASS: rotation rejects old credentials on both endpoints and preserves control sessions")
	if _, err = setXHTTP(false); err != nil {
		return err
	}
	for _, name := range []string{"xhttp", "xhttp-rotated"} {
		if err = sessions[name].revoked(); err != nil {
			return err
		}
		if err = expectRejected(name + ":7890"); err != nil {
			return err
		}
	}
	for _, name := range []string{"client", "bad-uuid"} {
		if err = sessions[name].echo(); err != nil {
			return err
		}
	}
	if err = coordinate("verify XHTTP withdrawal"); err != nil {
		return err
	}
	fmt.Println("PASS: XHTTP disabled under load; both RAW users continue")
	if _, err = setXHTTP(true); err != nil {
		return err
	}
	if err = checkEndpoints(); err != nil {
		return err
	}
	// A local SOCKS UDP association can establish a fresh authenticated
	// flow after re-enable. Verify the old TCP streams stayed closed.
	for _, name := range []string{"xhttp", "xhttp-rotated"} {
		if err = sessions[name].tcp.revoked(); err != nil {
			return errors.New("disabled TCP stream resumed")
		}
		if err = expectRejected(name + ":7890"); err != nil {
			return errors.New("retired XHTTP parent accepted a fresh stream")
		}
	}
	if err = coordinate("fresh XHTTP clients"); err != nil {
		return err
	}
	for _, name := range []string{"xhttp", "xhttp-rotated"} {
		s, err := openSessions(name + ":7890")
		if err != nil {
			return err
		}
		defer s.close()
		sessions[name] = s
	}
	if err = lifecycleMutation("DELETE", "users/second-test", ""); err != nil {
		return err
	}
	for _, name := range []string{"bad-uuid", "xhttp-rotated"} {
		if err = sessions[name].revoked(); err != nil {
			return err
		}
		if err = expectRejected(name + ":7890"); err != nil {
			return err
		}
	}
	for _, name := range []string{"client", "xhttp"} {
		if err = sessions[name].echo(); err != nil {
			return err
		}
	}
	baseline, err := stableTraffic()
	if err != nil {
		return err
	}
	data, err := json.Marshal(baseline)
	if err != nil {
		return errors.New("invalid restart baseline")
	}
	if err = os.WriteFile("/traffic-baseline/endpoints.json", data, 0600); err != nil {
		return errors.New("cannot save endpoint totals")
	}
	fmt.Println("PASS: re-enabled XHTTP retains keys; deletion removes both endpoints for one user")
	return nil
}

func checkEndpointTotals() error {
	var baseline trafficSnapshot
	data, err := os.ReadFile("/traffic-baseline/endpoints.json")
	if err != nil || json.Unmarshal(data, &baseline) != nil {
		return errors.New("cannot read endpoint totals")
	}
	after, err := stableTraffic()
	if err != nil || !sameTraffic(baseline, after) || baseline.AccountingEpoch != after.AccountingEpoch {
		return errors.New("restart changed endpoint totals")
	}
	return nil
}

func partialEndpoints() error {
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		view, err := endpointView()
		if err != nil {
			return err
		}
		if view.AppliedRevision == view.Revision || len(view.Endpoints) != 2 || !view.Endpoints[1].Enabled {
			return errors.New("occupied XHTTP falsely applied")
		}
		if view.VerifiedEndpoints != nil && len(*view.VerifiedEndpoints) > 0 {
			verified := *view.VerifiedEndpoints
			if !reflect.DeepEqual(verified[0], view.Endpoints[0]) || len(verified) > 1 && verified[1].Enabled {
				return errors.New("incorrect partial recovery")
			}
			var legacy connectionView
			if err = userAPI("GET", "connection", nil, 200, &legacy); err != nil || !reflect.DeepEqual(legacy.Connection, &verified[0].Connection) {
				return errors.New("verified RAW hidden after partial recovery")
			}
			if err = checkEndpointTotals(); err != nil {
				return err
			}
			if err = probe(); err != nil {
				return err
			}
			fmt.Println("PASS: occupied XHTTP on restart leaves verified RAW and management available")
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("RAW was not recovered")
}

func persistedEndpoints() error {
	view, err := endpointView()
	if err != nil {
		return err
	}
	deadline := time.Now().Add(25 * time.Second)
	for view.AppliedRevision != view.Revision && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		view, err = endpointView()
		if err != nil {
			return err
		}
	}
	if err := checkEndpoints(); err != nil {
		return err
	}
	live := []*liveSessions{}
	for _, name := range []string{"client", "xhttp"} {
		s, err := openSessions(name + ":7890")
		if err != nil {
			return err
		}
		defer s.close()
		live = append(live, s)
	}
	for _, name := range []string{"second", "xhttp-second", "bad-uuid", "xhttp-rotated"} {
		if err := expectRejected(name + ":7890"); err != nil {
			return err
		}
	}
	view, err = endpointView()
	if err != nil {
		return err
	}
	var op userOperation
	body := map[string]any{"enabled": true, "expectedRevision": view.Revision, "accessPolicy": map[string]any{"revision": 1, "expiresAt": time.Now().UTC().Add(5 * time.Second), "renew": false}}
	if err = userAPI("PUT", "users/local-test", body, 202, &op); err != nil {
		return err
	}
	if err = awaitRevision(op.Revision); err != nil {
		return err
	}
	for _, s := range live {
		if err = s.revoked(); err != nil {
			return err
		}
	}
	for _, name := range []string{"client", "xhttp"} {
		if err = expectRejected(name + ":7890"); err != nil {
			return err
		}
	}
	fmt.Println("PASS: both endpoints recovered after restart; autonomous expiry removes last user")
	return nil
}

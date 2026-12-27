package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func connectionSettings() *node.VLESS {
	// RFC 7748 Alice private/public key pair: an independent derivation oracle.
	raw, _ := hex.DecodeString("77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
	return &node.VLESS{Listen: "0.0.0.0", Port: 8443, Users: []node.User{{Name: "private-user", UUID: "f47ac10b-58cc-4372-a567-0e02b2c3d479"}}, Reality: node.Reality{Destination: "private-target.test:443", PrivateKey: base64.RawURLEncoding.EncodeToString(raw), ShortIDs: []string{"abcdef"}, ServerNames: []string{"target.test"}}}
}

func TestConnectionDescriptor(t *testing.T) {
	cfg := connectionSettings()
	h := NewWithServices("token", true, func(context.Context) (string, error) { return "v", nil }, Services{StartupVLESS: cfg})
	// The descriptor is an immutable startup snapshot, independent of live-user changes.
	cfg.Reality.ShortIDs[0] = "1234"
	cfg.Users = nil
	for _, auth := range []string{"", "Bearer wrong", "Bearer token"} {
		r := httptest.NewRequest("GET", "/api/v1/connection", nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if auth != "Bearer token" {
			if w.Code != 401 {
				t.Fatal("missing authentication")
			}
			continue
		}
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected response %d", w.Code)
		}
		var got struct {
			SchemaVersion int              `json:"schemaVersion"`
			Connection    *node.Connection `json:"connection"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		public, _ := hex.DecodeString("8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a")
		c := got.Connection
		if got.SchemaVersion != 1 || c == nil || c.Protocol != "vless" || c.Transport.Type != "raw" || c.Transport.Flow != node.VisionFlow || c.ListenPort != 8443 || c.Reality.PublicKey != base64.RawURLEncoding.EncodeToString(public) || strings.Join(c.Reality.ShortIDs, ",") != "abcdef" || strings.Join(c.Reality.ServerNames, ",") != "target.test" {
			t.Fatal("incorrect public descriptor")
		}
		for _, secret := range []string{cfg.Reality.PrivateKey, "privateKey", "users", "uuid", "private-user", "f47ac10b-58cc-4372-a567-0e02b2c3d479", "private-target", "destination", "listen\""} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("private material exposed")
			}
		}
	}
}

func TestConnectionAbsentOrInvalid(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*node.VLESS)
		absent bool
		code   int
	}{
		{name: "absent", absent: true, code: 200},
		{name: "bad encoding", change: func(v *node.VLESS) { v.Reality.PrivateKey = "secret-invalid-key" }, code: 503},
		{name: "bad length", change: func(v *node.VLESS) { v.Reality.PrivateKey = "YWJj" }, code: 503},
		{name: "bad port", change: func(v *node.VLESS) { v.Port = 0 }, code: 503},
		{name: "bad short ID", change: func(v *node.VLESS) { v.Reality.ShortIDs = []string{"zz"} }, code: 503},
		{name: "bad name", change: func(v *node.VLESS) { v.Reality.ServerNames = nil }, code: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := connectionSettings()
			if tc.absent {
				cfg = nil
			} else {
				tc.change(cfg)
			}
			h := NewWithServices("token", cfg != nil, nil, Services{StartupVLESS: cfg})
			r := httptest.NewRequest("GET", "/api/v1/connection", nil)
			r.Header.Set("Authorization", "Bearer token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("got %d", w.Code)
			}
			if tc.absent && strings.TrimSpace(w.Body.String()) != `{"schemaVersion":1,"connection":null}` {
				t.Fatal("missing explicit null")
			}
			if tc.code == 503 && strings.TrimSpace(w.Body.String()) != "connection settings unavailable" {
				t.Fatal("unsafe error")
			}
		})
	}
}

type managedAPIStore struct{ apiUsers }

func (s *managedAPIStore) InitializeManaged(ctx context.Context, _ *node.VLESS) (node.UserSnapshot, error) {
	return s.Snapshot(ctx)
}
func (s *managedAPIStore) CreateConnection(_ context.Context, c node.ConnectionChange, validatePort func(int) error) (node.Operation, error) {
	if err := validatePort(c.ListenPort); err != nil {
		return node.Operation{}, err
	}
	if _, err := c.NewSettings(); err != nil {
		return node.Operation{}, err
	}
	return node.Operation{Revision: 2, State: "queued"}, nil
}

type managedAPIRuntime struct{}

func (*managedAPIRuntime) ApplyUsers(context.Context, []node.User) error       { return nil }
func (*managedAPIRuntime) SweepRevoked(context.Context, []string) (int, error) { return 0, nil }
func (*managedAPIRuntime) ApplyState(context.Context, *node.VLESS) error       { return nil }
func (*managedAPIRuntime) ReservedPorts() []int                                { return []int{19090} }

func TestEndpointsAPI(t *testing.T) {
	c := node.XHTTPChange{Enabled: true, ListenPort: 8444, Transport: node.XHTTPTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}}
	settings, err := c.Settings(connectionSettings())
	if err != nil {
		t.Fatal(err)
	}
	store := &endpointStore{snapshot: node.UserSnapshot{Connection: settings, Revision: 3, Managed: true}}
	manager := node.NewUserManager(store, &managedAPIRuntime{}, 8080)
	handler := NewWithUsers("token", true, func(context.Context) (string, error) { return "version", nil }, manager)
	request := func(method, path, body, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer token")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}
	response := request("GET", "connection/endpoints", "", "")
	var view node.EndpointsView
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.VerifiedEndpoints == nil || len(*view.VerifiedEndpoints) != 0 || view.Revision != 3 || view.AppliedRevision != 0 || len(view.Endpoints) != 2 || view.Endpoints[1].Transport.Flow != "" || view.Endpoints[0].Transport.Flow != node.VisionFlow {
		t.Fatal("invalid public endpoint set")
	}
	for _, secret := range []string{"privateKey", "destination", "uuid", settings.Reality.PrivateKey, settings.XHTTP.Reality.PrivateKey} {
		if strings.Contains(response.Body.String(), secret) {
			t.Fatal("private material exposed")
		}
	}
	body := `{"expectedRevision":3,"enabled":false,"listenPort":8444,"transport":{"type":"xhttp","mode":"auto","path":"/test/"}}`
	enabled := strings.Replace(body, "false", "true", 1)
	for _, tc := range []struct {
		body, key string
		code      int
	}{
		{body, "disable", 202}, {body, "", 400}, {strings.Replace(body, "false", "null", 1), "missing", 400},
		{strings.Replace(enabled, "8444", "8080", 1), "reserved", 400}, {strings.Replace(enabled, "8444", "19090", 1), "reserved", 400},
		{strings.Replace(body, "8444", "8443", 1), "overlap", 400}, {strings.Replace(body, "/test/", "/../", 1), "path", 400},
		{strings.Replace(body, "auto", "stream-up", 1), "mode", 400}, {strings.Replace(body, `"mode"`, `"flow":"vision","mode"`, 1), "flow", 400},
		{strings.Replace(body, `"mode"`, `"host":"test","mode"`, 1), "host", 400}, {body + "{}", "trailing", 400},
	} {
		out := request("PUT", "connection/endpoints/xhttp", tc.body, tc.key)
		if out.Code != tc.code || tc.code == 202 && out.Header().Get("Location") != "/api/v1/operations/4" {
			t.Fatalf("endpoint request %s: got %d want %d", tc.key, out.Code, tc.code)
		}
	}
}

type endpointStore struct {
	managedAPIStore
	snapshot node.UserSnapshot
}

func (s *endpointStore) Snapshot(context.Context) (node.UserSnapshot, error) { return s.snapshot, nil }

func (s *managedAPIStore) ChangeXHTTP(context.Context, node.XHTTPChange, func(int) error) (node.Operation, error) {
	return node.Operation{}, node.ErrConflict
}

func (s *endpointStore) ChangeXHTTP(_ context.Context, c node.XHTTPChange, validatePort func(int) error) (node.Operation, error) {
	if c.Enabled {
		if err := validatePort(c.ListenPort); err != nil {
			return node.Operation{}, err
		}
	}
	if _, err := c.Settings(s.snapshot.Connection); err != nil {
		return node.Operation{}, err
	}
	return node.Operation{Revision: 4, State: "queued"}, nil
}

func TestDisableSavedReservedPort(t *testing.T) {
	for _, port := range []int{8080, 19090} {
		c := node.XHTTPChange{Enabled: true, ListenPort: port, Transport: node.XHTTPTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}}
		v, err := c.Settings(connectionSettings())
		if err != nil {
			t.Fatal(err)
		}
		manager := node.NewUserManager(&endpointStore{snapshot: node.UserSnapshot{Connection: v, Revision: 3, Managed: true}}, &managedAPIRuntime{}, 8080)
		if _, err = manager.ChangeXHTTP(context.Background(), c); err != node.ErrInvalid {
			t.Fatal("allowed reserved port")
		}
		c.Enabled = false
		if _, err = manager.ChangeXHTTP(context.Background(), c); err != nil {
			t.Fatal("reserved port prevented withdrawal")
		}
	}
}

func TestManagedIdleConnectionAPI(t *testing.T) {
	manager := node.NewUserManager(&managedAPIStore{}, &managedAPIRuntime{}, 18080)
	handler := NewWithServices("token", false, func(context.Context) (string, error) { return "version", nil }, Services{Users: manager})
	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/api/v1/status", "", 200},
		{"GET", "/api/v1/connection", "", 200},
		{"PUT", "/api/v1/connection", `{"expectedRevision":1,"transport":{"type":"raw"},"listenPort":8443,"reality":{"destination":"target.test:443","serverNames":["target.test"]}}`, 202},
		{"PUT", "/api/v1/connection", `{"expectedRevision":1,"transport":{"type":"raw"},"listenPort":18080,"reality":{"destination":"target.test:443","serverNames":["target.test"]}}`, 400},
		{"PUT", "/api/v1/connection", `{"expectedRevision":1,"transport":{"type":"raw"},"listenPort":19090,"reality":{"destination":"target.test:443","serverNames":["target.test"]}}`, 400},
		{"PUT", "/api/v1/connection", `{"expectedRevision":1,"transport":{"type":"xhttp"},"listenPort":8443,"reality":{"destination":"target.test:443","serverNames":["target.test"]}}`, 400},
		{"PUT", "/api/v1/connection", `{"expectedRevision":1,"privateKey":"never-accept"}`, 400},
		{"PUT", "/api/v1/connection", `null`, 400},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer token")
		req.Header.Set("Idempotency-Key", "create")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != tc.code {
			t.Fatalf("%s %s got %d want %d", tc.method, tc.path, out.Code, tc.code)
		}
		if tc.path == "/api/v1/status" {
			var status Status
			if json.Unmarshal(out.Body.Bytes(), &status) != nil || status.Status != "ready" || status.VPNConfigured || status.Capabilities.ConnectionEndpointsVersion != 1 || !status.Capabilities.ConnectionCreate || !status.Capabilities.UserDelete || !status.Capabilities.UserRotate {
				t.Fatal("idle status or managed capabilities incorrect")
			}
		}
	}
}

type unavailableManagedStore struct{ managedAPIStore }

func (s *unavailableManagedStore) Snapshot(context.Context) (node.UserSnapshot, error) {
	return node.UserSnapshot{}, node.ErrUnavailable
}
func TestDatabaseOutageDoesNotFalsifyHealthyCoreReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		manager := node.NewUserManager(&unavailableManagedStore{}, nil)
		go manager.Run(ctx)
		synctest.Wait()
		if manager.Status().Error == "" {
			t.Fatal("fixture did not observe unavailable desired state")
		}
		handler := NewWithServices("token", false, func(context.Context) (string, error) { return "version", nil }, Services{Users: manager})
		req := httptest.NewRequest("GET", "/api/v1/status", nil)
		req.Header.Set("Authorization", "Bearer token")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != 200 {
			t.Fatal("database control outage made a healthy core unready")
		}
		cancel()
		synctest.Wait()
	})
}

package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

type hyAPIStore struct {
	managedAPIStore
	changed node.Hysteria2Change
}

func (s *hyAPIStore) ChangeHysteria2(_ context.Context, c node.Hysteria2Change) (node.Operation, error) {
	s.changed = c
	return node.Operation{Revision: 2, State: "queued"}, nil
}

type hyAPIRuntime struct{}

func (hyAPIRuntime) Reconcile(context.Context, node.UserSnapshot) error { return nil }
func (hyAPIRuntime) Ready() (int64, string)                             { return 1, "v2.14.1" }
func (hyAPIRuntime) Stop(context.Context)                               {}

func TestHysteria2API(t *testing.T) {
	store := &hyAPIStore{}
	store.snapshot = node.UserSnapshot{Managed: true, Revision: 1, Hysteria2: &node.Hysteria2Settings{Enabled: true, IP: "192.0.2.1", CACertificate: "public", CAPrivateKey: "private"}}
	manager := node.NewUserManager(store, &managedAPIRuntime{})
	manager.WithHysteria2(hyAPIRuntime{})
	h := NewWithUsers("token", true, func(context.Context) (string, error) { return "v", nil }, manager)
	request := func(method, path, body, key, auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", auth)
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if request("GET", "hysteria2", "", "", "").Code != 401 {
		t.Fatal("missing authentication")
	}
	got := request("GET", "hysteria2", "", "", "Bearer token")
	var view node.Hysteria2View
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &view) != nil || !view.Ready || view.CACertificate != "public" || strings.Contains(got.Body.String(), "private") {
		t.Fatal("invalid public descriptor")
	}
	status := request("GET", "status", "", "", "Bearer token")
	if status.Code != 200 || !strings.Contains(status.Body.String(), `"hysteria2Version":1`) {
		t.Fatal("missing capability")
	}
	for _, body := range []string{
		`{"enabled":true,"expectedRevision":1}`, `{"enabled":false,"ip":null,"expectedRevision":1}`, `{"enabled":false,"credentials":[],"expectedRevision":1}`, `{"enabled":true,"ip":"192.0.2.1","credentials":null,"expectedRevision":1}`, `{"enabled":true,"ip":"192.0.2.1","credentials":[{"extra":1}],"expectedRevision":1}`, `{"enabled":true,"ip":"192.0.2.1","expectedRevision":1} {}`,
	} {
		if request("PUT", "hysteria2", body, "key", "Bearer token").Code != 400 {
			t.Fatal("accepted malformed request")
		}
	}
	body := `{"enabled":false,"expectedRevision":1}`
	if request("PUT", "hysteria2", body, "", "Bearer token").Code != 400 {
		t.Fatal("missing idempotency key")
	}
	response := request("PUT", "hysteria2", body, "key", "Bearer token")
	if response.Code != 202 || response.Header().Get("Location") != "/api/v1/operations/2" || store.changed.Key != "key" || store.changed.Enabled {
		t.Fatal("disable operation not queued")
	}
}

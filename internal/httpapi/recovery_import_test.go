package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

type recoveryImportStore struct {
	managedAPIStore
	received []node.UserChange
}

func (s *recoveryImportStore) ReconcileAccessPolicy(context.Context, time.Time, ...node.AccessExpiryObservation) (node.UserSnapshot, error) {
	return s.snapshot, nil
}
func (s *recoveryImportStore) AccessPolicyEvents(context.Context, int64) ([]node.AccessPolicyEvent, error) {
	return nil, nil
}
func (s *recoveryImportStore) Change(_ context.Context, c node.UserChange) (node.Operation, error) {
	s.received = append(s.received, c)
	return node.Operation{Revision: 3, State: "queued"}, nil
}

func TestRecoveryImportCapabilityAndStrictRequest(t *testing.T) {
	store := &recoveryImportStore{}
	manager := node.NewUserManager(store, &managedAPIRuntime{})
	handler := NewWithUsers("token", true, func(context.Context) (string, error) { return "version", nil }, manager)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer token")
		r.Header.Set("Idempotency-Key", "import")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		return out
	}
	status := request("GET", "/api/v1/status", "")
	var got Status
	if json.Unmarshal(status.Body.Bytes(), &got) != nil || got.Capabilities.RecoveryImportVersion != 1 {
		t.Fatal("missing import capability")
	}
	const path = "/api/v1/users/alice"
	const prefix = `{"uuid":"f47ac10b-58cc-4372-a567-0e02b2c3d479","enabled":true,"expectedRevision":2,"recoveryImport":`
	const policy = `{"policyRevision":7,"expiresAt":null,"forceHold":false,"expiryEnforced":true}`
	for _, body := range []string{
		prefix + `null}`,
		prefix + `{"policyRevision":7,"expiresAt":null,"forceHold":false}}`,
		prefix + `{"policyRevision":7,"expiresAt":null,"expiryEnforced":true}}`,
		prefix + `{"policyRevision":7,"forceHold":false,"expiryEnforced":true}}`,
		prefix + `{"policyRevision":7,"expiresAt":"2026-01-01T10:00:00+02:00","forceHold":true,"expiryEnforced":false}}`,
		prefix + `{"policyRevision":7,"expiresAt":null,"forceHold":false,"expiryEnforced":false,"unknown":true}}`,
		prefix + `{"policyRevision":7,"expiresAt":null,"forceHold":false,"expiryEnforced":false,"continuity":null}}`,
		prefix + `{"policyRevision":7,"expiresAt":null,"forceHold":false,"expiryEnforced":false,"continuity":{"sourceFenced":false,"clockSynchronized":true,"controllerUtc":"2026-01-01T10:00:00Z"}}}`,
		prefix + policy + `,"accessPolicy":{"revision":8,"expiresAt":null,"renew":true}}`,
		`{"enabled":true,"expectedRevision":2,"recoveryImport":` + policy + `}`,
	} {
		if out := request("PUT", path, body); out.Code != 400 {
			t.Fatal("invalid import accepted")
		}
	}
	if out := request("POST", path+"/rotate", prefix+policy+`}`); out.Code != 400 {
		t.Fatal("import permitted on rotation")
	}
	if len(store.received) != 0 {
		t.Fatal("invalid changes reached store")
	}
	out := request("PUT", path, prefix+policy+`}`)
	if out.Code != 202 || out.Header().Get("Location") != "/api/v1/operations/3" || strings.Contains(out.Body.String(), "f47ac10b") {
		t.Fatal("invalid import acknowledgment")
	}
	if len(store.received) != 1 || store.received[0].RecoveryImport == nil || !store.received[0].RecoveryImport.ExpiryEnforced || store.received[0].RecoveryImport.PolicyRevision != 7 {
		t.Fatal("lost expiry policy")
	}
	body := prefix + `{"policyRevision":7,"expiresAt":"2030-01-01T10:00:00Z","forceHold":false,"expiryEnforced":false,"continuity":{"sourceFenced":true,"clockSynchronized":true,"controllerUtc":"2026-01-01T10:00:00Z"}}}`
	if out = request("PUT", path, body); out.Code != 202 || len(store.received) != 2 || store.received[1].RecoveryImport.Continuity == nil {
		t.Fatal("lost continuity evidence")
	}
}

func TestRecoveryImportUnavailableWithoutAccessPolicy(t *testing.T) {
	store := &managedAPIStore{}
	manager := node.NewUserManager(store, &managedAPIRuntime{})
	if manager.RecoveryImportSupported() {
		t.Fatal("advertised import without durable policy")
	}
	if _, err := manager.Change(t.Context(), node.UserChange{RecoveryImport: &node.RecoveryImport{}}); err != node.ErrUnavailable || store.changes != 0 {
		t.Fatal("unsupported import reached store")
	}
}

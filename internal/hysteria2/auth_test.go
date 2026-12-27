package hysteria2

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

type accessFunc func(context.Context, string) (node.ManagedUser, int64, error)

func (fn accessFunc) Hysteria2User(ctx context.Context, hash string) (node.ManagedUser, int64, error) {
	return fn(ctx, hash)
}

func TestAuthAndRevocation(t *testing.T) {
	password := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	hash, _ := node.Hysteria2Hash(password)
	user := node.ManagedUser{Name: "alice", Enabled: true, CredentialRevision: 1, Hysteria2PasswordHash: hash}
	snap := node.UserSnapshot{Revision: 1, Users: []node.ManagedUser{user}}
	var denied bool
	r := &registry{sessions: map[string]*session{}, store: accessFunc(func(_ context.Context, h string) (node.ManagedUser, int64, error) {
		if denied || h != hash {
			return node.ManagedUser{}, 0, errors.New("unavailable")
		}
		return user, 1, nil
	})}
	r.update(snap)
	r.applied(1, nil)
	auth := func(secret string) string {
		req := httptest.NewRequest("POST", "/auth", strings.NewReader(`{"auth":"`+secret+`","addr":"127.0.0.1:1234","tx":0}`))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var response struct {
			OK bool
			ID string
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.OK != (response.ID != "") {
			t.Fatal("invalid HTTP Auth response")
		}
		return response.ID
	}
	a, b := auth(password), auth(password)
	if a == "" || b == "" || a == b {
		t.Fatal("missing or reused session ID")
	}
	denied = true
	if auth(password) != "" || auth("invalid") != "" {
		t.Fatal("authorized invalid password or failed SQL")
	}
	denied = false
	deadline := time.Now().Add(-time.Second)
	snap.Users[0].ExpiresAt = &deadline
	ids := r.update(node.UserSnapshot{Revision: 2, Users: snap.Users})
	if len(ids) != 2 || !slices.Contains(ids, a) || !slices.Contains(ids, b) || auth(password) != "" {
		t.Fatal("expiry missed existing or new session")
	}
	// An unacknowledged kick remains pending through re-enable.
	snap.Users[0].ExpiresAt = nil
	ids = r.update(node.UserSnapshot{Revision: 3, Users: snap.Users})
	if len(ids) != 2 {
		t.Fatal("lost pending revocation")
	}
	r.applied(3, ids)
	if len(r.update(node.UserSnapshot{Revision: 3, Users: snap.Users})) != 0 {
		t.Fatal("repeated acknowledged kick")
	}
}

func TestAuthReadRacingRotation(t *testing.T) {
	password := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	hash, _ := node.Hysteria2Hash(password)
	old := node.ManagedUser{Name: "alice", Enabled: true, CredentialRevision: 1, Hysteria2PasswordHash: hash}
	entered, release := make(chan struct{}), make(chan struct{})
	r := &registry{sessions: map[string]*session{}, store: accessFunc(func(_ context.Context, h string) (node.ManagedUser, int64, error) {
		close(entered)
		<-release
		return old, 1, nil
	})}
	r.update(node.UserSnapshot{Revision: 1, Users: []node.ManagedUser{old}})
	r.applied(1, nil)
	result := make(chan string, 1)
	go func() { result <- r.authorize(t.Context(), password) }()
	<-entered
	rotated := old
	rotated.CredentialRevision = 2
	r.update(node.UserSnapshot{Revision: 2, Users: []node.ManagedUser{rotated}})
	r.applied(2, nil)
	close(release)
	if <-result != "" || len(r.sessions) != 0 {
		t.Fatal("stale authorization admitted after rotation")
	}
}

package hysteria2

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

type accessStore interface {
	Hysteria2User(context.Context, string) (node.ManagedUser, int64, error)
}

type session struct {
	name       string
	credential int64
	admitted   time.Time
	observed   bool
	revoked    bool
	kicked     bool
}

// The registry belongs to exactly one child. Its mutex linearizes admission
// against the policy switch and the list of IDs to kick, never across I/O.
type registry struct {
	store    accessStore
	mu       sync.Mutex
	revision int64
	users    map[string]node.ManagedUser
	sessions map[string]*session
}

func (r *registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Auth string `json:"auth"`
		Addr string `json:"addr"`
		Tx   uint64 `json:"tx"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1024))
	decoder.DisallowUnknownFields()
	if req.Method != http.MethodPost || req.URL.Path != "/auth" || decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	id := r.authorize(req.Context(), body.Auth)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		OK bool   `json:"ok"`
		ID string `json:"id"`
	}{id != "", id})
}

func (r *registry) authorize(ctx context.Context, password string) string {
	hash, err := node.Hysteria2Hash(password)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	user, revision, err := r.store.Hysteria2User(ctx, hash)
	if err != nil {
		return ""
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return ""
	}
	id := hex.EncodeToString(nonce[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.users[user.Name]
	if !ok || r.revision == 0 || revision != r.revision || current.CredentialRevision != user.CredentialRevision || current.Hysteria2PasswordHash != hash || len(r.sessions) >= maxSessions || ctx.Err() != nil {
		return ""
	}
	now := time.Now()
	if allowed, _ := node.EffectiveAccess(user, now); !allowed {
		return ""
	}
	if allowed, _ := node.EffectiveAccess(current, now); !allowed {
		return ""
	}
	r.sessions[id] = &session{name: user.Name, credential: user.CredentialRevision, admitted: now}
	return id
}

const maxSessions = 16384

func (r *registry) update(snapshot node.UserSnapshot) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if snapshot.Revision != 0 && snapshot.Revision != r.revision {
		r.users = make(map[string]node.ManagedUser, len(snapshot.Users))
		for _, u := range snapshot.Users {
			r.users[u.Name] = u
		}
	}
	if snapshot.Revision != r.revision {
		r.revision = 0
	}
	now := time.Now()
	var ids []string
	for id, session := range r.sessions {
		user, ok := r.users[session.name]
		allowed, _ := node.EffectiveAccess(user, now)
		if !ok || !allowed || user.CredentialRevision != session.credential {
			session.revoked = true
		}
		if session.revoked && !session.kicked {
			ids = append(ids, id)
		}
	}
	return ids
}

func (r *registry) applied(revision int64, ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		if session := r.sessions[id]; session != nil {
			session.kicked = true
		}
	}
	r.revision = revision
}

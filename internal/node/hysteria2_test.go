package node

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"testing"
	"time"
)

func TestHysteria2ChainAndRenewal(t *testing.T) {
	for _, ip := range []string{"192.0.2.1", "2001:db8::1"} {
		now := time.Now()
		settings, err := NewHysteria2Settings(ip, now)
		if err != nil {
			t.Fatal("missing CA")
		}
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM([]byte(settings.CACertificate))
		var previous *x509.Certificate
		for _, date := range []time.Time{now, now.AddDate(1, 0, 0)} {
			bundle, _, err := settings.IssueLeaf(date)
			if err != nil {
				t.Fatal("missing leaf")
			}
			pair, err := tls.X509KeyPair(bundle, bundle)
			if err != nil || len(pair.Certificate) != 2 || previous != nil && pair.Leaf.Equal(previous) {
				t.Fatal("key pair or leaf renewal invalid")
			}
			if _, err = pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: ip, CurrentTime: date}); err != nil {
				t.Fatal("invalid IP SAN")
			}
			if _, err = pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "192.0.2.2", CurrentTime: date}); err == nil {
				t.Fatal("wrong IP accepted")
			}
			previous = pair.Leaf
		}
		settings.CAPrivateKey = "wrong"
		if settings.Validate(now) == nil {
			t.Fatal("invalid CA accepted")
		}
	}
}

type hyRuntime struct {
	err      error
	revision int64
}

func (r *hyRuntime) Reconcile(_ context.Context, s UserSnapshot) error {
	r.revision = s.Revision
	return r.err
}
func (r *hyRuntime) Ready() (int64, string) { return r.revision, "v2.14.1" }
func (r *hyRuntime) Stop(context.Context)   {}

func TestHysteria2FailureDoesNotReloadVLESS(t *testing.T) {
	state := UserSnapshot{Revision: 1, Managed: true, Connection: &VLESS{Port: 8443}}
	s := &memoryUsers{snapshot: state}
	v := &managedCore{}
	hy := &hyRuntime{}
	m := NewUserManager(s, v)
	m.WithHysteria2(hy)
	m.step(t.Context())
	s.snapshot.Revision++
	s.snapshot.Hysteria2 = &Hysteria2Settings{Enabled: true}
	hy.err = errors.New("control failed")
	m.step(t.Context())
	if v.states != 1 || m.Status().AppliedRevision != 1 || m.Status().Error == "" {
		t.Fatal("failed HY2 reloaded VLESS or acknowledged operation")
	}
	hy.err = nil
	m.step(t.Context())
	if v.states != 1 || m.Status().AppliedRevision != 2 || m.Status().Error != "" {
		t.Fatal("HY2 retry reloaded VLESS")
	}
	s.readErr = ErrUnavailable
	m.step(t.Context())
	if hy.revision != 0 {
		t.Fatal("database failure did not fence admissions")
	}
}

type changingRuntime struct {
	target     *managedCore
	generation string
}

func (r *changingRuntime) Current() (ManagedRuntime, string) {
	if r.target == nil {
		return nil, ""
	}
	return r.target, r.generation
}
func (r *changingRuntime) ReservedPorts() []int { return []int{19090} }

func TestNewGenerationRequiresFreshPolicy(t *testing.T) {
	expiry := time.Now().Add(time.Hour)
	state := UserSnapshot{Revision: 1, Managed: true, Connection: &VLESS{Port: 8443}, Hysteria2: &Hysteria2Settings{Enabled: true}, Users: []ManagedUser{{Name: "alice", Enabled: true, ExpiresAt: &expiry}}}
	s := &memoryUsers{snapshot: state}
	live := &changingRuntime{target: &managedCore{}, generation: "one"}
	hy := &hyRuntime{}
	m := NewManagedUserManager(s, live)
	m.WithHysteria2(hy)
	m.step(t.Context())
	if live.target.states != 1 || m.Status().AppliedRevision != 1 {
		t.Fatal("initial application failed")
	}
	live.target = nil
	s.snapshot.Revision++
	s.snapshot.Users[0].Enabled = false
	m.step(t.Context())
	if m.Status().AppliedRevision != 0 || hy.revision != 2 {
		t.Fatal("replacement blocked HY2 revocation or exposed stale application")
	}
	live.target = &managedCore{}
	live.generation = "two"
	s.readErr = ErrUnavailable
	m.now = func() time.Time { return expiry.Add(time.Second) }
	m.step(t.Context())
	if live.target.states != 0 || m.Status().AppliedRevision != 0 || hy.revision != 0 {
		t.Fatal("stale policy reached replacement")
	}
	s.readErr = nil
	m.step(t.Context())
	if live.target.states != 1 || len(live.target.settings.Users) != 0 || m.Status().AppliedRevision != 2 {
		t.Fatal("fresh revocation missing")
	}
	live.target = &managedCore{}
	live.generation = "three"
	m.step(t.Context())
	if live.target.states != 1 || len(live.target.settings.Users) != 0 || m.Status().AppliedRevision != 2 {
		t.Fatal("unchanged revision was not applied to replacement")
	}
}

func TestExpiryDuringManagedCoreAndDatabaseOutage(t *testing.T) {
	now := time.Now()
	deadline := now.Add(time.Hour)
	state := UserSnapshot{Revision: 1, Managed: true, Connection: &VLESS{Port: 8443}, Users: []ManagedUser{{Name: "alice", Enabled: true, ExpiresAt: &deadline}}}
	store := &observingUsers{memoryUsers: memoryUsers{snapshot: state}}
	live := &changingRuntime{target: &managedCore{}, generation: "one"}
	m := NewManagedUserManager(store, live)
	m.now = func() time.Time { return now }
	m.step(t.Context())
	live.target = nil
	store.snapshot.Revision++
	store.snapshot.Users = []ManagedUser{{Name: "alice", Enabled: true, ExpiresAt: &deadline, RenewalRevision: 2}}
	m.step(t.Context())
	store.readErr = ErrUnavailable
	m.now = func() time.Time { return deadline }
	for range 1025 {
		m.step(t.Context())
	}
	if len(m.expiryObservations) != 1 || m.expiryObservations[0].RenewalRevision != 2 {
		t.Fatal("expiry observations duplicated or stale")
	}
	live.target = &managedCore{}
	live.generation = "two"
	m.now = func() time.Time { return now }
	m.step(t.Context())
	if live.target.states != 0 {
		t.Fatal("started from stale policy")
	}
	store.readErr = nil
	m.step(t.Context())
	if live.target.states != 1 || len(live.target.settings.Users) != 0 || store.snapshot.Users[0].ExpiryEnforcedRevision == 0 || len(m.expiryObservations) != 0 {
		t.Fatal("recovery after clock rollback lost expiry")
	}
}

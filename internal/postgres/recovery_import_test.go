package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func TestRecoveryImportPolicyAndRestart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	future, past := now.Add(time.Hour), now.Add(-time.Hour)
	proof := &node.RecoveryContinuity{SourceFenced: true, ClockSynchronized: true, ControllerUTC: now}
	for _, tc := range []struct {
		name                    string
		policy                  node.RecoveryImport
		disabled, hold, latched bool
	}{
		{"unlimited", node.RecoveryImport{PolicyRevision: 7}, false, false, false},
		{"disabled", node.RecoveryImport{PolicyRevision: 7}, true, false, false},
		{"uncertain", node.RecoveryImport{PolicyRevision: 7, ExpiresAt: &future}, false, true, false},
		{"fenced", node.RecoveryImport{PolicyRevision: 7, ExpiresAt: &future, Continuity: proof}, false, false, false},
		{"manual hold", node.RecoveryImport{PolicyRevision: 7, ForceHold: true, Continuity: proof}, false, true, false},
		{"expired", node.RecoveryImport{PolicyRevision: 7, ExpiresAt: &past, Continuity: proof}, false, true, true},
		{"latch without deadline", node.RecoveryImport{PolicyRevision: 7, ExpiryEnforced: true, Continuity: proof}, false, true, true},
		{"latched and disabled", node.RecoveryImport{PolicyRevision: 7, ExpiryEnforced: true, ExpiresAt: &future}, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, dsn := testStore(t)
			if _, err := s.InitializeManaged(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CreateConnection(ctx, connectionRequest(1, "create"), allowPort); err != nil {
				t.Fatal(err)
			}
			c := node.UserChange{Key: "add", ExpectedRevision: 2, Name: "alice", UUID: testUUID, Enabled: !tc.disabled, RecoveryImport: &tc.policy}
			op, err := s.Change(ctx, c)
			if err != nil || op.Revision != 3 || op.State != "queued" {
				t.Fatal("import failed")
			}
			before, err := s.Snapshot(ctx)
			if err != nil || len(before.Users) != 1 {
				t.Fatal("missing imported user")
			}
			s.Close()
			s, err = Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if replay, err := s.Change(ctx, c); err != nil || replay != op {
				t.Fatal("import replay failed")
			}
			snap, err := s.ReconcileAccessPolicy(ctx, now)
			if err != nil || snap.Revision != op.Revision || len(snap.Users) != 1 {
				t.Fatal("restart changed desired revision")
			}
			user := snap.Users[0]
			if user.Enabled == tc.disabled || user.UUID != testUUID || user.PolicyRevision != 7 || user.CredentialRevision != op.Revision {
				t.Fatal("imported identity or administrative policy changed")
			}
			if (user.RecoveryHoldID != "") != tc.hold || user.RecoveryHoldID != before.Users[0].RecoveryHoldID ||
				tc.hold && user.RecoveryHoldRevision != 7 || (user.ExpiryEnforcedRevision != 0) != tc.latched {
				t.Fatal("restart lost protection")
			}
			if (len(snap.Active()) == 1) != (!tc.disabled && !tc.hold) {
				t.Fatal("incorrect runtime admission")
			}
			if tc.policy.ExpiresAt != nil && !tc.policy.ExpiresAt.Equal(*user.ExpiresAt) || tc.policy.ExpiresAt == nil && user.ExpiresAt != nil {
				t.Fatal("deadline changed")
			}
			events, err := s.AccessPolicyEvents(ctx, 0)
			if err != nil || (len(events) == 1) != tc.latched {
				t.Fatal("incorrect expiry history")
			}
			if tc.latched && (events[0].PolicyRevision != 7 || events[0].CredentialRevision != 3 || events[0].Revision != 3) {
				t.Fatal("wrong latch attribution")
			}
			if tc.name == "fenced" {
				snap, err = s.ReconcileAccessPolicy(ctx, future)
				if err != nil || len(snap.Active()) != 0 || snap.Users[0].ExpiryEnforcedRevision != 4 {
					t.Fatal("normal expiry not enforced")
				}
			}
		})
	}
}

func TestRecoveryImportConflictsAndExplicitRelease(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	c := node.UserChange{Key: "add", ExpectedRevision: 1, Name: "alice", UUID: testUUID, Enabled: true, RecoveryImport: &node.RecoveryImport{PolicyRevision: 7, ExpiryEnforced: true}}
	if _, err := s.Change(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("idle import accepted")
	}
	if _, err := s.CreateConnection(ctx, connectionRequest(1, "create"), allowPort); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Change(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("stale revision accepted")
	}
	c.ExpectedRevision = 2
	for _, proof := range []*node.RecoveryContinuity{
		{ClockSynchronized: true, ControllerUTC: time.Now()},
		{SourceFenced: true, ControllerUTC: time.Now()},
		{SourceFenced: true, ClockSynchronized: true, ControllerUTC: time.Now().Add(-time.Hour)},
	} {
		c.RecoveryImport.Continuity = proof
		if _, err := s.Change(ctx, c); !errors.Is(err, node.ErrInvalid) {
			t.Fatal("untrusted proof accepted")
		}
	}
	c.RecoveryImport.Continuity = nil
	if _, err := s.Change(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.RecoveryImport.ExpiryEnforced = false
	if _, err := s.Change(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("changed key payload accepted")
	}
	c.Key, c.ExpectedRevision = "new", 3
	if _, err := s.Change(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("existing user overwritten")
	}
	renewal := node.UserChange{Key: "renew", Name: "alice", Enabled: true, ExpectedRevision: 3, AccessPolicy: &node.AccessPolicyChange{Revision: 8, Renew: true}}
	if _, err := s.Change(ctx, renewal); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(ctx)
	if err != nil || len(snap.Active()) != 0 || snap.Users[0].RecoveryHoldID == "" || snap.Users[0].ExpiryEnforcedRevision == 0 {
		t.Fatal("ordinary renewal cleared protection")
	}
	hold := snap.Users[0].RecoveryHoldID
	renewal.Key, renewal.ExpectedRevision, renewal.AccessPolicy.Revision = "release", 4, 9
	renewal.AccessPolicy.Recovery = &node.AccessRecoveryRelease{HoldID: testUUID, ClockSynchronized: true, ControllerUTC: time.Now().UTC()}
	if _, err := s.Change(ctx, renewal); !errors.Is(err, node.ErrConflict) {
		t.Fatal("foreign hold released")
	}
	renewal.AccessPolicy.Recovery.HoldID = hold
	if _, err := s.Change(ctx, renewal); err != nil {
		t.Fatal(err)
	}
	snap, err = s.Snapshot(ctx)
	if err != nil || len(snap.Active()) != 1 || snap.Users[0].RecoveryHoldID != "" || snap.Users[0].ExpiryEnforcedRevision != 0 ||
		snap.Users[0].ReleasedRecoveryHoldID != hold || snap.Users[0].RecoveryReleasePolicyRevision != 9 {
		t.Fatal("missing release receipt")
	}
	if _, err := s.Change(ctx, node.UserChange{Key: "delete", Kind: "delete", Name: "alice", ExpectedRevision: 5}); err != nil {
		t.Fatal(err)
	}
	c.Key, c.ExpectedRevision, c.UUID = "new-again", 6, "00000000-0000-4000-8000-000000000001"
	if _, err := s.Change(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("tombstone overwritten")
	}
}

func TestRecoveryImportIndependentPasswords(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeTCP(ctx, node.TCPChange{Protocol: "anytls", Key: "tls", ExpectedRevision: 1, IP: "192.0.2.1", ListenPort: 8443}, allowPort); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeHysteria2(ctx, node.Hysteria2Change{Key: "hy", ExpectedRevision: 2, Enabled: true, IP: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	c := node.UserChange{Key: "add", ExpectedRevision: 3, Name: "alice", UUID: testUUID, Enabled: true, RecoveryImport: &node.RecoveryImport{PolicyRevision: 7, ForceHold: true}}
	for _, creds := range [][2]string{{"", hySecret(1)}, {hySecret(1), ""}, {hySecret(1), hySecret(1)}} {
		c.AnyTLSPassword, c.Hysteria2Password = creds[0], creds[1]
		if _, err := s.Change(ctx, c); err == nil {
			t.Fatal("missing or reused password accepted")
		}
	}
	c.AnyTLSPassword, c.Hysteria2Password = hySecret(1), hySecret(2)
	if _, err := s.Change(ctx, c); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(ctx)
	if err != nil || len(snap.Active()) != 0 || snap.Users[0].AnyTLSPassword != c.AnyTLSPassword {
		t.Fatal("held TCP credentials changed")
	}
	hash, _ := node.PasswordHash(c.Hysteria2Password)
	user, rev, err := s.Hysteria2User(ctx, hash)
	if err != nil || rev != snap.Revision || user.RecoveryHoldID != snap.Users[0].RecoveryHoldID {
		t.Fatal("HY2 missing policy")
	}
	if active, _ := node.EffectiveAccess(user, time.Now()); active {
		t.Fatal("HY2 bypassed hold")
	}
}

func TestRecoveryImportConcurrentWriters(t *testing.T) {
	ctx := t.Context()
	s, _ := testStore(t)
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateConnection(ctx, connectionRequest(1, "create"), allowPort); err != nil {
		t.Fatal(err)
	}
	a := node.UserChange{Key: "a", Name: "alice", UUID: testUUID, ExpectedRevision: 2, Enabled: true, RecoveryImport: &node.RecoveryImport{PolicyRevision: 7, ForceHold: true}}
	b := a
	b.Key, b.Name, b.UUID = "b", "bob", "00000000-0000-4000-8000-000000000001"
	results := make(chan error, 2)
	for _, c := range []node.UserChange{a, b} {
		go func() { _, err := s.Change(ctx, c); results <- err }()
	}
	one, two := <-results, <-results
	if !(one == nil && errors.Is(two, node.ErrConflict) || two == nil && errors.Is(one, node.ErrConflict)) {
		t.Fatal("imports did not serialize")
	}
	snap, err := s.Snapshot(ctx)
	if err != nil || snap.Revision != 3 || len(snap.Users) != 1 || snap.Users[0].RecoveryHoldID == "" || len(snap.Active()) != 0 {
		t.Fatal("partially committed competing import")
	}
	if snap.Users[0].Name == "alice" {
		a = b
	}
	a.ExpectedRevision = snap.Revision
	if _, err := s.Change(ctx, a); err != nil {
		t.Fatal("fresh revision failed")
	}
	snap, err = s.Snapshot(ctx)
	if err != nil || len(snap.Users) != 2 || snap.Users[0].RecoveryHoldID == snap.Users[1].RecoveryHoldID {
		t.Fatal("holds must be independent")
	}
}

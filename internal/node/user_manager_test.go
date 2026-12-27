package node

import (
	"context"
	"errors"
	"testing"
	"time"
)

type memoryUsers struct {
	snapshot           UserSnapshot
	readErr, recordErr error
	recorded           []int64
}

func (s *memoryUsers) Initialize(context.Context, []User) (UserSnapshot, error) {
	return s.snapshot, nil
}
func (s *memoryUsers) Snapshot(context.Context) (UserSnapshot, error)        { return s.snapshot, s.readErr }
func (s *memoryUsers) Change(context.Context, UserChange) (Operation, error) { return Operation{}, nil }
func (s *memoryUsers) Operation(context.Context, int64) (Operation, error)   { return Operation{}, nil }
func (s *memoryUsers) RecordApply(_ context.Context, revision int64, message string) error {
	if message == "" {
		s.recorded = append(s.recorded, revision)
	}
	return s.recordErr
}

type userCore struct {
	applies  int
	applyErr error
	revoked  []string
	sweepErr error
}

func (c *userCore) ApplyUsers(context.Context, []User) error { c.applies++; return c.applyErr }
func (c *userCore) SweepRevoked(_ context.Context, names []string) (int, error) {
	c.revoked = append([]string{}, names...)
	return 0, c.sweepErr
}

func TestReconcileRetriesResultWithoutReloadAndSweepsDuringDBOutage(t *testing.T) {
	s := &memoryUsers{snapshot: UserSnapshot{Revision: 1, Users: []ManagedUser{{Name: "disabled", Enabled: false}}}, recordErr: errors.New("database failed")}
	c := &userCore{}
	m := NewUserManager(s, c)
	m.step(context.Background())
	if c.applies != 1 || m.Status().AppliedRevision != 1 || m.Status().Error == "" {
		t.Fatal("application/result state conflated")
	}
	s.recordErr = nil
	m.step(context.Background())
	if c.applies != 1 || m.Status().Error != "" {
		t.Fatal("replayed core after uncertain DB result")
	}
	c.revoked = nil
	s.readErr = errors.New("offline")
	m.step(context.Background())
	if len(c.revoked) != 1 || c.revoked[0] != "disabled" || c.applies != 1 {
		t.Fatal("outage stopped revocation sweep or reloaded core")
	}
}
func TestReconcileNeverMarksFailedOrNewerRevisionApplied(t *testing.T) {
	s := &memoryUsers{snapshot: UserSnapshot{Revision: 2}}
	c := &userCore{applyErr: errors.New("failed")}
	m := NewUserManager(s, c)
	m.step(context.Background())
	if m.Status().AppliedRevision != 0 || len(s.recorded) != 0 {
		t.Fatal("marked failure applied")
	}
	s.snapshot.Revision = 3
	c.applyErr = nil
	m.step(context.Background())
	if m.Status().AppliedRevision != 3 || len(s.recorded) != 1 || s.recorded[0] != 3 {
		t.Fatal("recorded wrong revision")
	}
	c.sweepErr = errors.New("late sessions")
	m.step(context.Background())
	if m.Status().CleanupState != "retrying" || m.Status().AppliedRevision != 3 {
		t.Fatal("cleanup conflated with credentials")
	}
}

func TestAmbiguousApplyUsesLatestCleanupIntentDuringDBOutage(t *testing.T) {
	for _, enable := range []bool{true, false} {
		s := &memoryUsers{snapshot: UserSnapshot{Revision: 1, Users: []ManagedUser{{Name: "alice", Enabled: !enable}}}}
		core := &userCore{}
		m := NewUserManager(s, core)
		m.step(context.Background())
		s.snapshot = UserSnapshot{Revision: 2, Users: []ManagedUser{{Name: "alice", Enabled: enable}}}
		core.applyErr = errors.New("reload reply lost")
		m.step(context.Background())
		s.readErr = errors.New("database offline")
		core.revoked = nil
		m.step(context.Background())
		if m.Status().AppliedRevision != 1 || m.Status().CleanupState != "retrying" {
			t.Fatal("uncertain revision reported verified")
		}
		if enable && len(core.revoked) != 0 {
			t.Fatal("stale cleanup disconnected re-enabled user")
		}
		if !enable && (len(core.revoked) != 1 || core.revoked[0] != "alice") {
			t.Fatal("lost pending revocation during outage")
		}
	}
}

func TestPendingVerifiedResultSurvivesNewerRevision(t *testing.T) {
	for _, newerFails := range []bool{false, true} {
		s := &memoryUsers{snapshot: UserSnapshot{Revision: 1}, recordErr: errors.New("result write failed")}
		core := &userCore{}
		m := NewUserManager(s, core)
		m.step(context.Background())
		s.recorded = nil
		s.snapshot.Revision = 2
		s.recordErr = nil
		if newerFails {
			core.applyErr = errors.New("newer application failed")
		}
		m.step(context.Background())
		if len(s.recorded) == 0 || s.recorded[0] != 1 {
			t.Fatal("lost pending verified result when a newer revision arrived")
		}
		if core.applies != 2 {
			t.Fatal("new desired state was not attempted after saving prior result")
		}
		if newerFails && (len(s.recorded) != 1 || m.Status().AppliedRevision != 1) {
			t.Fatal("failed newer revision displaced verified result")
		}
		if !newerFails && (len(s.recorded) != 2 || s.recorded[1] != 2) {
			t.Fatal("did not record successful revisions in order")
		}
	}
}

func TestPendingResultWriteBlocksNewApplyButContinuesCleanup(t *testing.T) {
	s := &memoryUsers{snapshot: UserSnapshot{Revision: 1, Users: []ManagedUser{{Name: "disabled"}}}, recordErr: errors.New("result write unavailable")}
	core := &userCore{}
	m := NewUserManager(s, core)
	m.step(context.Background())
	s.snapshot = UserSnapshot{Revision: 2}
	core.revoked = nil
	m.step(context.Background())
	if core.applies != 1 || m.Status().AppliedRevision != 1 || m.Status().Error == "" {
		t.Fatal("overwrote unrecorded applied revision")
	}
	if len(core.revoked) != 1 || core.revoked[0] != "disabled" {
		t.Fatal("pending result write stopped existing revocation cleanup")
	}
}

type managedCore struct {
	userCore
	settings *TCP
	states   int
}

func (c *managedCore) ReservedPorts() []int { return []int{19090} }

func (c *managedCore) ApplyState(_ context.Context, v *TCP) error {
	c.states++
	c.settings = v
	return c.applyErr
}
func TestOneWriterPublishesOnlyVerifiedConnectionSnapshot(t *testing.T) {
	s := &memoryUsers{snapshot: UserSnapshot{Revision: 1, Managed: true}}
	core := &managedCore{}
	m := NewUserManager(s, core)
	m.step(context.Background())
	if m.Connection() != nil || m.Status().AppliedRevision != 1 || core.states != 1 {
		t.Fatal("idle state not applied")
	}
	request := ConnectionChange{ListenPort: 8443}
	request.Transport.Type = "raw"
	request.Reality.Destination = "target.test:443"
	request.Reality.ServerNames = []string{"target.test"}
	settings, err := request.NewSettings()
	if err != nil {
		t.Fatal(err)
	}
	s.snapshot = UserSnapshot{Revision: 2, Managed: true, Connection: settings.TCP(), Users: []ManagedUser{{Name: "stable", RuntimeName: "credential", UUID: "f47ac10b-58cc-4372-a567-0e02b2c3d479", Enabled: true}}}
	core.applyErr = errors.New("bind failed")
	m.step(context.Background())
	if m.Connection() != nil || m.Status().AppliedRevision != 1 {
		t.Fatal("failed connection published")
	}
	core.applyErr = nil
	m.step(context.Background())
	if m.Connection() == nil || m.Status().AppliedRevision != 2 || core.settings == nil || len(core.settings.Users) != 1 || core.settings.Users[0].Name != "credential" || core.applies != 0 {
		t.Fatal("connection and users not applied coherently through one writer")
	}
	public := m.Connection()
	public.Reality.ShortIDs[0] = "changed"
	if m.Connection().Reality.ShortIDs[0] == "changed" {
		t.Fatal("public read mutated applied state")
	}
}

type managedExpiryStore struct{ memoryUsers }

func (s *managedExpiryStore) InitializeManaged(ctx context.Context, _ *VLESS) (UserSnapshot, error) {
	return s.Snapshot(ctx)
}
func (*managedExpiryStore) CreateConnection(context.Context, ConnectionChange, func(int) error) (Operation, error) {
	return Operation{}, ErrUnavailable
}
func (*managedExpiryStore) ChangeTransport(context.Context, TransportChange, func(int) error) (Operation, error) {
	return Operation{}, ErrUnavailable
}

type partialRuntime struct {
	managedCore
	unverified bool
}

func (c *partialRuntime) VerifiedConnection() *TCP {
	if c.unverified {
		return nil
	}
	raw := *c.settings
	raw.VLESS = &VLESSSettings{Reality: raw.VLESS.Reality, Transport: ConnectionTransport{Type: "raw", Flow: VisionFlow}}
	return &raw
}

func TestEmergencyExpiryPublishesVerifiedTransportWithoutAdvancingRevision(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	deadline := now.Add(time.Hour)
	raw := validVLESS()
	x := raw
	x.Transport = ConnectionTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}
	store := &managedExpiryStore{}
	store.snapshot = UserSnapshot{Revision: 1, Managed: true, Connection: raw.TCP(), Users: []ManagedUser{{Name: "local", UUID: raw.Users[0].UUID, Enabled: true, ExpiresAt: &deadline}}}
	core := &partialRuntime{}
	manager := NewUserManager(store, core)
	manager.now = func() time.Time { return now }
	manager.step(ctx)
	store.snapshot.Revision = 2
	store.snapshot.Connection = x.TCP()
	core.applyErr = errors.New("candidate rejected")
	manager.step(ctx)
	view, err := manager.ConnectionView(ctx)
	if err != nil || view.Connection.Transport.Type != "raw" || view.DesiredConnection.Transport.Type != "xhttp" || view.AppliedRevision != 1 {
		t.Fatal("failed transition obscured previous transport")
	}
	store.readErr = ErrUnavailable
	core.applyErr = nil
	manager.now = func() time.Time { return deadline }
	manager.step(ctx)
	store.readErr = nil
	view, err = manager.ConnectionView(ctx)
	if err != nil || len(core.settings.Users) != 0 || view.Connection.Transport.Type != "xhttp" || view.AppliedRevision != 1 || len(store.recorded) != 1 {
		t.Fatal("offline expiry failed to remove credentials or advanced revision")
	}
}

func TestEmergencyExpiryAtAppliedRevision(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	deadline := now.Add(time.Hour)
	settings := validVLESS()
	settings.Transport = ConnectionTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}
	store := &managedExpiryStore{}
	store.snapshot = UserSnapshot{Revision: 7, Managed: true, Connection: settings.TCP(), Users: []ManagedUser{{Name: "local", UUID: settings.Users[0].UUID, Enabled: true, ExpiresAt: &deadline}}}
	core := &partialRuntime{unverified: true}
	manager := NewUserManager(store, core)
	manager.now = func() time.Time { return now }
	manager.step(ctx)
	store.readErr = ErrUnavailable
	core.applyErr = errors.New("uncertain reload")
	manager.now = func() time.Time { return deadline }
	manager.step(ctx)
	store.readErr = nil
	view, err := manager.ConnectionView(ctx)
	if err != nil || view.Revision != 7 || view.AppliedRevision != 7 || view.DesiredConnection.Transport.Type != "xhttp" || view.Connection != nil || len(core.settings.Users) != 0 {
		t.Fatal("stale verified transport after failed expiry")
	}
}

type delayedSnapshotStore struct {
	managedExpiryStore
	entered chan struct{}
	resume  chan struct{}
}

func (s *delayedSnapshotStore) Snapshot(ctx context.Context) (UserSnapshot, error) {
	if s.entered != nil {
		entered := s.entered
		s.entered = nil
		close(entered)
		select {
		case <-ctx.Done():
			return UserSnapshot{}, ctx.Err()
		case <-s.resume:
		}
	}
	return s.managedExpiryStore.Snapshot(ctx)
}

func TestConnectionViewRetriesAcrossVerifiedPublication(t *testing.T) {
	for _, tc := range []struct {
		name             string
		recovery, cancel bool
	}{
		{name: "applied"},
		{name: "recovery", recovery: true},
		{name: "cancelled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			raw := validVLESS()
			x := raw
			x.Transport = ConnectionTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}
			enabled := x.TCP()
			store := &delayedSnapshotStore{}
			core := &partialRuntime{}
			manager := NewUserManager(store, core)
			store.snapshot = UserSnapshot{Revision: 1, Managed: true, Connection: raw.TCP()}
			if tc.recovery {
				store.snapshot.Connection = enabled
			}
			manager.step(ctx)

			entered := make(chan struct{})
			store.entered, store.resume = entered, make(chan struct{})
			type result struct {
				view ConnectionView
				err  error
			}
			results := make(chan result, 1)
			go func() {
				view, err := manager.ConnectionView(ctx)
				results <- result{view, err}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("snapshot did not start")
			}
			store.snapshot = UserSnapshot{Revision: 2, Managed: true, Connection: enabled}
			if tc.recovery {
				core.applyErr = errors.New("XHTTP ownership lost")
			}
			manager.step(ctx)
			store.snapshot = UserSnapshot{Revision: 3, Managed: true, Connection: raw.TCP()}
			if tc.cancel {
				cancel()
			}
			close(store.resume)
			got := <-results
			if tc.cancel {
				if !errors.Is(got.err, context.Canceled) {
					t.Fatal("cancelled read returned a view")
				}
				return
			}
			if got.err != nil || got.view.Revision != 3 || got.view.DesiredConnection.Transport.Type != "raw" {
				t.Fatal("stale desired transport")
			}
			if tc.recovery {
				if got.view.AppliedRevision != 1 || got.view.Connection.Transport.Type != "raw" {
					t.Fatal("stale verified transport after failure")
				}
			} else if got.view.AppliedRevision != 2 || got.view.Connection.Transport.Type != "xhttp" {
				t.Fatal("mixed SQL and local revisions")
			}
		})
	}
}

func TestTransportCleanupRetriesWithoutReapplying(t *testing.T) {
	settings := validVLESS()
	settings.Transport = ConnectionTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}
	store := &managedExpiryStore{}
	store.snapshot = UserSnapshot{Revision: 2, Managed: true, Connection: settings.TCP()}
	core := &managedCore{}
	core.sweepErr = errors.New("sweep limit")
	manager := NewUserManager(store, core)
	manager.step(t.Context())
	if status := manager.Status(); status.AppliedRevision != 2 || status.CleanupState != "retrying" || manager.Connection() == nil || len(store.recorded) != 1 {
		t.Fatal("cleanup failure obscured verified connection")
	}
	core.sweepErr = nil
	manager.step(t.Context())
	if status := manager.Status(); status.CleanupState != "observed_empty" || core.states != 1 || len(store.recorded) != 1 {
		t.Fatal("cleanup retry reapplied serving listener")
	}
}

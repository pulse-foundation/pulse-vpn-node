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
	settings *VLESS
	states   int
}

func (c *managedCore) ReservedPorts() []int { return []int{19090} }

func (c *managedCore) ApplyState(_ context.Context, v *VLESS) error {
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
	s.snapshot = UserSnapshot{Revision: 2, Managed: true, Connection: settings, Users: []ManagedUser{{Name: "stable", RuntimeName: "credential", UUID: "f47ac10b-58cc-4372-a567-0e02b2c3d479", Enabled: true}}}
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
func (*managedExpiryStore) ChangeXHTTP(context.Context, XHTTPChange, func(int) error) (Operation, error) {
	return Operation{}, ErrUnavailable
}

type partialRuntime struct {
	managedCore
	unverified bool
}

func (c *partialRuntime) VerifiedConnection() *VLESS {
	if c.unverified {
		return nil
	}
	raw := *c.settings
	raw.XHTTP = nil
	return &raw
}

func TestEmergencyExpiryPublishesRecoveredEndpointsWithoutAdvancingRevision(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	deadline := now.Add(time.Hour)
	raw := validVLESS()
	change := XHTTPChange{Enabled: true, ListenPort: 8444, Transport: XHTTPTransport{Type: XHTTPID, Mode: "auto", Path: "/test/"}}
	settings, err := change.Settings(&raw)
	if err != nil {
		t.Fatal(err)
	}
	store := &managedExpiryStore{}
	store.snapshot = UserSnapshot{Revision: 1, Managed: true, Connection: &raw, Users: []ManagedUser{{Name: "local", UUID: raw.Users[0].UUID, Enabled: true, ExpiresAt: &deadline}}}
	core := &partialRuntime{}
	manager := NewUserManager(store, core)
	manager.now = func() time.Time { return now }
	manager.step(ctx)
	store.snapshot.Revision = 2
	store.snapshot.Connection = settings
	core.applyErr = errors.New("XHTTP port occupied")
	manager.step(ctx)
	view, err := manager.Endpoints(ctx)
	if err != nil || view.VerifiedEndpoints == nil || len(*view.VerifiedEndpoints) != 1 || (*view.VerifiedEndpoints)[0].ID != RawID {
		t.Fatal("missing verified RAW after partial recovery")
	}
	store.readErr = ErrUnavailable
	core.applyErr = nil
	manager.now = func() time.Time { return deadline }
	manager.step(ctx)
	if len(core.settings.Users) != 0 || core.states != 3 {
		t.Fatal("offline expiry failed to withdraw the credential")
	}
	store.readErr = nil
	view, err = manager.Endpoints(ctx)
	if err != nil || view.VerifiedEndpoints == nil || len(*view.VerifiedEndpoints) != 2 || !(*view.VerifiedEndpoints)[1].Enabled || (*view.VerifiedEndpoints)[1].ID != XHTTPID {
		t.Fatal("emergency application left stale verified endpoints")
	}
	if view.AppliedRevision != 1 || len(store.recorded) != 1 || store.recorded[0] != 1 {
		t.Fatal("emergency application acknowledged a pending revision")
	}
}

func TestEmergencyExpiryAtAppliedRevision(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unverified bool
		want       int
	}{
		{name: "RAW recovered", want: 1},
		{name: "recovery failed", unverified: true, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC()
			deadline := now.Add(time.Hour)
			raw := validVLESS()
			change := XHTTPChange{Enabled: true, ListenPort: 8444, Transport: XHTTPTransport{Type: XHTTPID, Mode: "auto", Path: "/test/"}}
			settings, err := change.Settings(&raw)
			if err != nil {
				t.Fatal(err)
			}
			store := &managedExpiryStore{}
			store.snapshot = UserSnapshot{Revision: 7, Managed: true, Connection: settings, Users: []ManagedUser{{Name: "local", UUID: raw.Users[0].UUID, Enabled: true, ExpiresAt: &deadline}}}
			core := &partialRuntime{unverified: tc.unverified}
			manager := NewUserManager(store, core)
			manager.now = func() time.Time { return now }
			manager.step(ctx)
			// A new SQL read returns distinct settings with the same public topology.
			copy := *settings
			copy.Users = nil
			store.snapshot.Connection = &copy
			if view, err := manager.Endpoints(ctx); err != nil || view.VerifiedEndpoints != nil || view.AppliedRevision != 7 {
				t.Fatal("matching topology should omit verifiedEndpoints")
			}
			store.readErr = ErrUnavailable
			core.applyErr = errors.New("XHTTP ownership lost")
			manager.now = func() time.Time { return deadline }
			manager.step(ctx)
			store.readErr = nil
			view, err := manager.Endpoints(ctx)
			if err != nil || view.Revision != 7 || view.AppliedRevision != 7 || len(view.Endpoints) != 2 || !view.Endpoints[1].Enabled {
				t.Fatal("emergency application changed desired topology or revision")
			}
			if len(core.settings.Users) != 0 || view.VerifiedEndpoints == nil || *view.VerifiedEndpoints == nil || len(*view.VerifiedEndpoints) != tc.want {
				t.Fatal("missing verified topology after emergency application")
			}
			if tc.want == 1 && (*view.VerifiedEndpoints)[0].ID != RawID {
				t.Fatal("expected verified RAW only")
			}
		})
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

func TestEndpointsRetriesAcrossVerifiedPublication(t *testing.T) {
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
			change := XHTTPChange{Enabled: true, ListenPort: 8444, Transport: XHTTPTransport{Type: XHTTPID, Mode: "auto", Path: "/test/"}}
			enabled, err := change.Settings(&raw)
			if err != nil {
				t.Fatal(err)
			}
			store := &delayedSnapshotStore{}
			core := &partialRuntime{}
			manager := NewUserManager(store, core)
			store.snapshot = UserSnapshot{Revision: 1, Managed: true, Connection: &raw}
			if tc.recovery {
				store.snapshot.Connection = enabled
			}
			manager.step(ctx)

			entered := make(chan struct{})
			store.entered, store.resume = entered, make(chan struct{})
			type result struct {
				view EndpointsView
				err  error
			}
			results := make(chan result, 1)
			go func() {
				view, err := manager.Endpoints(ctx)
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
			change.Enabled = false
			disabled, err := change.Settings(enabled)
			if err != nil {
				t.Fatal(err)
			}
			store.snapshot = UserSnapshot{Revision: 3, Managed: true, Connection: disabled}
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
			if got.err != nil || got.view.Revision != 3 || got.view.VerifiedEndpoints == nil || got.view.Endpoints[1].Enabled {
				t.Fatal("missing desired withdrawal or verified topology")
			}
			verified := *got.view.VerifiedEndpoints
			if tc.recovery {
				if got.view.AppliedRevision != 1 || len(verified) != 1 || verified[0].ID != RawID {
					t.Fatal("stale verified endpoints after recovery")
				}
			} else if got.view.AppliedRevision != 2 || len(verified) != 2 || !verified[1].Enabled {
				t.Fatal("mixed SQL and local revisions")
			}
		})
	}
}

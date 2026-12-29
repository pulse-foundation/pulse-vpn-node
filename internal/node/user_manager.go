package node

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"time"
)

type UserRuntimeStatus struct {
	AppliedRevision  int64  `json:"appliedRevision"`
	ApplyingRevision int64  `json:"applyingRevision,omitempty"`
	CleanupState     string `json:"cleanupState"`
	Error            string `json:"error,omitempty"`
}
type UsersView struct {
	Recovery *RecoveryStatus   `json:"recovery,omitempty"`
	Revision int64             `json:"revision"`
	Users    []ManagedUser     `json:"users"`
	Runtime  UserRuntimeStatus `json:"runtime"`
}

// UserManager has one application-owned writer. API calls only commit intent;
// polling and retries survive the lifetime of any individual HTTP request.
type UserManager struct {
	hy                 Hysteria2Runtime
	hyEnabled          bool
	hyRevision         int64
	latestPolicy       UserSnapshot // most recent SQL policy, independent of TCP availability
	verifiedSettings   *TCP         // writer-owned, including effective users
	reservedPorts      []int
	store              UserStore
	runtime            UserRuntime
	source             ManagedRuntimeSource
	generation         string
	attempted          bool
	mu                 sync.RWMutex
	status             UserRuntimeStatus
	applied            UserSnapshot // writer-owned; never exposed to HTTP callers
	cleanup            UserSnapshot // latest attempted intent, including an uncertain reload
	verifiedVersion    uint64       // incremented on every local topology publication under mu
	verified           *TCP         // immutable verified connection, protected by mu
	recorded           bool
	now                func() time.Time
	expiryObservations []AccessExpiryObservation
	emergencyPending   bool
}

func NewUserManager(store UserStore, runtime UserRuntime, reservedPorts ...int) *UserManager {
	return &UserManager{now: time.Now, reservedPorts: slices.Clone(reservedPorts), store: store, runtime: runtime, status: UserRuntimeStatus{CleanupState: "pending"}}
}
func NewManagedUserManager(store UserStore, source ManagedRuntimeSource, reservedPorts ...int) *UserManager {
	m := NewUserManager(store, nil, reservedPorts...)
	m.source = source
	return m
}

func (m *UserManager) currentGeneration() bool {
	if m.source == nil {
		return true
	}
	_, generation := m.source.Current()
	return generation != "" && generation == m.generation
}

// Only the writer swaps its target. A fresh SQL read must follow capture of
// the new child, so an earlier read can never resurrect revoked credentials.
func (m *UserManager) selectRuntime() {
	if m.source == nil {
		return
	}
	runtime, generation := m.source.Current()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.generation != generation {
		m.generation = generation
		m.attempted = false
		m.verified = nil
		m.verifiedSettings = nil
		m.verifiedVersion++
		m.applied = UserSnapshot{}
		m.recorded = false
		m.status = UserRuntimeStatus{CleanupState: "pending"}
	}
	m.runtime = runtime
}

func (m *UserManager) Managed() bool { _, ok := m.store.(ManagedStore); return ok }
func (m *UserManager) Connection() *Connection {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.currentGeneration() {
		return nil
	}
	public, _ := DescribeConnection(m.verified)
	return public
}

func (m *UserManager) CreateConnection(ctx context.Context, c ConnectionChange) (Operation, error) {
	store, ok := m.store.(ManagedStore)
	if !ok {
		return Operation{}, ErrUnavailable
	}
	return store.CreateConnection(ctx, c, m.validatePort)
}
func (m *UserManager) validatePort(port int) error {
	var reserved []int
	if m.source != nil {
		reserved = m.source.ReservedPorts()
	} else if runtime, ok := m.runtime.(ManagedRuntime); ok {
		reserved = runtime.ReservedPorts()
	} else {
		return ErrUnavailable
	}
	if slices.Contains(m.reservedPorts, port) || slices.Contains(reserved, port) {
		return ErrInvalid
	}
	return nil
}

func (m *UserManager) Status() UserRuntimeStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.currentGeneration() {
		return UserRuntimeStatus{CleanupState: "retrying", Error: "TCP listener unavailable"}
	}
	return m.status
}
func (m *UserManager) View(ctx context.Context) (UsersView, error) {
	snapshot, err := m.store.Snapshot(ctx)
	if err != nil {
		return UsersView{}, err
	}
	return UsersView{Recovery: snapshot.Recovery, Revision: snapshot.Revision, Users: snapshot.Users, Runtime: m.Status()}, nil
}
func (m *UserManager) RecoveryImportSupported() bool {
	return m.Managed() && m.AccessPolicySupported()
}

func (m *UserManager) Change(ctx context.Context, change UserChange) (Operation, error) {
	if change.RecoveryImport != nil && !m.RecoveryImportSupported() {
		return Operation{}, ErrUnavailable
	}
	if change.Hysteria2Password != "" && !m.Hysteria2Supported() {
		return Operation{}, ErrInvalid
	}
	return m.store.Change(ctx, change)
}
func (m *UserManager) Operation(ctx context.Context, revision int64) (Operation, error) {
	return m.store.Operation(ctx, revision)
}

func (m *UserManager) Run(ctx context.Context) {
	if m.hy != nil {
		defer func() {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			m.hy.Stop(stop)
		}()
	}
	delay := time.Second
	for ctx.Err() == nil {
		failed := m.step(ctx)
		if failed {
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		} else {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *UserManager) step(ctx context.Context) bool {
	m.selectRuntime()
	message := ""
	now := m.now().UTC() // UTC strips Go's monotonic reading; deadlines are wall-clock values.
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	var snapshot UserSnapshot
	var err error
	if store, ok := m.store.(AccessPolicyStore); ok {
		snapshot, err = store.ReconcileAccessPolicy(readCtx, now, m.expiryObservations...)
	} else {
		snapshot, err = m.store.Snapshot(readCtx)
	}
	cancel()
	if err != nil {
		message = "desired user state unavailable"
	} else {
		m.latestPolicy = snapshot
	}
	hyErr := m.reconcileHysteria2(ctx, m.latestPolicy, err == nil)
	if err == nil {
		m.expiryObservations = nil // SQL committed the matching epochs or an explicit newer renewal superseded them.
		// Do not overwrite a verified result whose durable acknowledgement is
		// still pending. Retry it before the next runtime transition, even when
		// that newer transition will fail. Existing revocation sweeps continue.
		if m.runtime == nil {
			message = "TCP listener unavailable"
		} else if !m.recordApplied(ctx) {
			message = "user application result unavailable"
		} else if snapshot.Revision != m.applied.Revision {
			// An errored controller call may already have applied. Never keep
			// disconnecting a re-enabled identity from an older verified snapshot;
			// also retain newly disabled identities for best-effort cleanup.
			m.cleanup = snapshot
			m.mu.Lock()
			m.status.ApplyingRevision = snapshot.Revision
			m.status.CleanupState = "pending"
			m.mu.Unlock()
			applyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err = m.applySnapshot(applyCtx, snapshot, true)
			cancel()
			if err == nil && !m.generationVerified() {
				err = ErrUnavailable
			}
			if err != nil || hyErr != nil {
				message = "user configuration application failed"
				if hyErr != nil && err == nil {
					message = "Hysteria 2 application failed"
				}
				saveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				_ = m.store.RecordApply(saveCtx, snapshot.Revision, message)
				cancel()
			} else {
				m.applied = snapshot
				m.mu.Lock()
				m.status.AppliedRevision = snapshot.Revision
				m.mu.Unlock()
				m.emergencyPending = false
				m.recorded = false
			}
		}
		if message == "" && hyErr != nil {
			message = "Hysteria 2 application failed"
		}
		if message == "" && !m.recordApplied(ctx) {
			message = "user application result unavailable"
		}
	}
	// A local DB/result-write outage must not extend a known deadline. Remove
	// only expired credentials from the latest attempted snapshot, keep sweeping,
	// and persist the observed deadline before any later re-enable after recovery.
	// Only the latest SQL policy owns renewal epochs. The cleanup snapshot
	// can belong to a dead child or predate an acknowledged renewal.
	m.expiryObservations = latchExpired(&m.latestPolicy, now, m.expiryObservations)
	due := len(latchExpired(&m.cleanup, now, nil)) != 0
	if (due || m.emergencyPending || m.renewalDue()) && (m.source == nil || m.attempted) {
		applyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := m.applySnapshot(applyCtx, m.cleanup, false)
		cancel()
		m.emergencyPending = err != nil
		if err != nil {
			message = "TCP reconciliation pending"
		}
	}
	cleanup := "pending"
	if m.cleanup.Revision > 0 && m.runtime != nil && (m.source == nil || m.attempted) {
		sweepCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		closed, err := m.runtime.SweepRevoked(sweepCtx, m.cleanup.Revoked())
		cancel()
		cleanup = "observed_empty"
		if closed > 0 {
			cleanup = "pending"
		}
		if err != nil {
			cleanup = "retrying"
			if message == "" {
				message = "session cleanup pending"
			}
		}
		if m.cleanup.Revision != m.applied.Revision || hyErr != nil {
			cleanup = "retrying"
		}
	}
	m.mu.Lock()
	m.status = UserRuntimeStatus{AppliedRevision: m.applied.Revision, CleanupState: cleanup, Error: message}
	m.mu.Unlock()
	return message != ""
}

// Copy on first expiry so other holders of this snapshot remain immutable.
// The local latch prevents duplicate observations across failed SQL retries.
func latchExpired(snapshot *UserSnapshot, now time.Time, observations []AccessExpiryObservation) []AccessExpiryObservation {
	initial := len(observations)
	for i, u := range snapshot.Users {
		if u.ExpiryEnforcedRevision != 0 || u.ExpiresAt == nil || now.Before(*u.ExpiresAt) {
			continue
		}
		if len(observations) == initial {
			snapshot.Users = slices.Clone(snapshot.Users)
		}
		snapshot.Users[i].ExpiryEnforcedRevision = snapshot.Revision
		observations = append(observations, AccessExpiryObservation{Name: u.Name, RenewalRevision: u.RenewalRevision, ObservedAt: now})
	}
	return observations
}

func (m *UserManager) reconcileHysteria2(ctx context.Context, snapshot UserSnapshot, fresh bool) error {
	if m.hy == nil || snapshot.Revision == 0 {
		return nil
	}
	m.mu.Lock()
	m.hyEnabled = snapshot.Hysteria2 != nil && snapshot.Hysteria2.Enabled
	m.hyRevision = snapshot.Revision
	m.mu.Unlock()
	apply, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if !fresh {
		// Retain attempted policy for expiry and revocation, but do not
		// launch a child or authorize a new session from stale intent.
		snapshot.Revision = 0
	}
	return m.hy.Reconcile(apply, snapshot)
}

func (m *UserManager) generationVerified() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.currentGeneration()
}

func (m *UserManager) recordApplied(ctx context.Context) bool {
	if !m.generationVerified() {
		return false
	}
	if m.applied.Revision == 0 || m.recorded {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := m.store.RecordApply(ctx, m.applied.Revision, ""); err != nil {
		return false
	}
	m.recorded = true
	return true
}

func (m *UserManager) renewalDue() bool {
	r, ok := m.runtime.(interface{ RenewalDue() bool })
	return ok && r.RenewalDue()
}

func (m *UserManager) applySnapshot(ctx context.Context, snapshot UserSnapshot, advanceRevision bool) error {
	if m.runtime == nil {
		return ErrUnavailable
	}
	if !snapshot.Managed {
		return m.runtime.ApplyUsers(ctx, snapshot.Active())
	}
	runtime, ok := m.runtime.(ManagedRuntime)
	if !ok {
		return ErrUnavailable
	}
	var settings *TCP
	if snapshot.Connection != nil {
		v := *snapshot.Connection
		v.Users = snapshot.Active()
		settings = &v
	}
	// An HY2-only change must not reload the TCP listener. Compare
	// effective settings, not just desired revisions or user names.
	if m.hy != nil && settings != nil && reflect.DeepEqual(m.verifiedSettings, settings) && !m.renewalDue() {
		return nil
	}
	m.verifiedSettings = nil
	// A controller call can change the socket before its result arrives. Do
	// not advertise the previous transport during an unverified transition.
	m.mu.Lock()
	m.verified = nil
	m.verifiedVersion++
	m.mu.Unlock()
	m.attempted = true
	err := runtime.ApplyState(ctx, settings)
	verified := snapshot.Connection
	if err != nil {
		// A failed candidate may still leave a verified previous connection.
		reporter, ok := runtime.(interface{ VerifiedConnection() *TCP })
		verified = nil
		if ok {
			verified = reporter.VerifiedConnection()
		}
	}
	m.mu.Lock()
	m.verified = verified
	m.verifiedVersion++
	// Emergency expiry changes local service without acknowledging SQL intent.
	if err == nil {
		m.verifiedSettings = settings
		if advanceRevision && m.hy == nil {
			m.status.AppliedRevision = snapshot.Revision
		}
	}
	m.mu.Unlock()
	return err
}

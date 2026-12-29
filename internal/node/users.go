package node

import (
	"context"
	"errors"
	"time"
)

var ErrConflict = errors.New("user state conflict")
var ErrNotFound = errors.New("user or operation not found")
var ErrInvalid = errors.New("invalid user change")
var ErrUnavailable = errors.New("user management unavailable")

// UserRuntime is optional; adapters must explicitly implement live user changes.
// Calls are serialized by the reconciler and must not restart the core.
type UserRuntime interface {
	ApplyUsers(context.Context, []User) error
	// SweepRevoked closes only sessions attributed to these immutable user names.
	// An empty observation is not a strict drain barrier; callers keep sweeping.
	SweepRevoked(context.Context, []string) (int, error)
}

type ManagedUser struct {
	AnyTLSPassword                string     `json:"-"`
	Activation                    int64      `json:"-"`
	Hysteria2PasswordHash         string     `json:"-"`
	ReleasedRecoveryHoldID        string     `json:"releasedRecoveryHoldId,omitempty"`
	RecoveryReleasePolicyRevision int64      `json:"recoveryReleasePolicyRevision,omitempty"`
	RecoveryHoldID                string     `json:"recoveryHoldId,omitempty"`
	RecoveryHoldRevision          int64      `json:"recoveryHoldRevision,omitempty"`
	RenewalRevision               int64      `json:"-"`
	ExpiresAt                     *time.Time `json:"expiresAt"`
	PolicyRevision                int64      `json:"policyRevision"`
	ExpiryEnforcedRevision        int64      `json:"expiryEnforcedRevision"`
	Name                          string     `json:"name"`
	RuntimeName                   string     `json:"-"`
	CredentialRevision            int64      `json:"credentialRevision"`
	UUID                          string     `json:"-"`
	Enabled                       bool       `json:"enabled"`
}
type RecoveryStatus struct {
	RequestID       string `json:"requestId,omitempty"`
	RestoreRevision int64  `json:"restoreRevision"`
	Generation      string `json:"generation"`
	Pending         bool   `json:"pending"`
}

type UserSnapshot struct {
	Hysteria2    *Hysteria2Settings
	Recovery     *RecoveryStatus
	Revision     int64
	Users        []ManagedUser
	Connection   *TCP
	Managed      bool
	RevokedNames []string
}

func (s UserSnapshot) Active() []User {
	users := []User{}
	for _, u := range s.Users {
		if enabled, _ := EffectiveAccess(u, time.Now()); enabled {
			name := u.RuntimeName
			if name == "" {
				name = u.Name
			}
			user := User{Name: name, UUID: u.UUID, Activation: u.Activation}
			if s.Connection != nil && s.Connection.AnyTLS != nil {
				user.UUID = ""
				user.AnyTLSPassword = u.AnyTLSPassword
			}
			users = append(users, user)
		}
	}
	return users
}
func (s UserSnapshot) Revoked() []string {
	names := append([]string{}, s.RevokedNames...)
	for _, u := range s.Users {
		if enabled, _ := EffectiveAccess(u, time.Now()); !enabled {
			name := u.RuntimeName
			if name == "" {
				name = u.Name
			}
			names = append(names, name)
		}
	}
	return names
}

// UserChange keeps a stable accounting name. UUID is required for creation or
// explicit rotation, omitted for enable/disable and deletion. Retired UUIDs are
// never reused; rotation preserves enabled state and accounting.
type UserChange struct {
	RecoveryImport    *RecoveryImport
	AnyTLSPassword    string
	Hysteria2Password string
	AccessPolicy      *AccessPolicyChange
	Kind              string // empty/update, delete, or rotate
	Key               string
	Name              string
	UUID              string
	Enabled           bool
	ExpectedRevision  int64
}

// RecoveryImport is creation-only. Missing continuity means the source could
// have latched a finite deadline after the controller's last observation.
type RecoveryImport struct {
	PolicyRevision int64               `json:"policyRevision"`
	ExpiresAt      *time.Time          `json:"expiresAt"`
	ForceHold      bool                `json:"forceHold"`
	ExpiryEnforced bool                `json:"expiryEnforced"`
	Continuity     *RecoveryContinuity `json:"continuity,omitempty"`
}

type RecoveryContinuity struct {
	SourceFenced      bool      `json:"sourceFenced"`
	ClockSynchronized bool      `json:"clockSynchronized"`
	ControllerUTC     time.Time `json:"controllerUtc"`
}

type Operation struct {
	Revision int64  `json:"revision"`
	State    string `json:"state"`
	Error    string `json:"error,omitempty"`
}

// UserStore commits desired state, revision and idempotent operation atomically.
// Implementations must sanitize errors and return coherent, ordered snapshots.
type UserStore interface {
	Initialize(context.Context, []User) (UserSnapshot, error)
	Snapshot(context.Context) (UserSnapshot, error)
	Change(context.Context, UserChange) (Operation, error)
	Operation(context.Context, int64) (Operation, error)
	RecordApply(context.Context, int64, string) error
}

// ManagedStore extends the same revision stream with its connection.
// InitializeManaged imports a legacy startup file once, never overwriting SQL state.
type ManagedStore interface {
	UserStore
	InitializeManaged(context.Context, *VLESS) (UserSnapshot, error)
	// Check ports only for new mutations, after resolving idempotency. The
	// callback reads immutable runtime settings and must not perform I/O.
	CreateConnection(context.Context, ConnectionChange, func(int) error) (Operation, error)
	ChangeTransport(context.Context, TransportChange, func(int) error) (Operation, error)
}

// ManagedRuntimeSource exposes one owned, currently live generation. A nil
// runtime means the listener is unavailable and cannot accept a configuration.
type ManagedRuntimeSource interface {
	Current() (ManagedRuntime, string)
	ReservedPorts() []int
}

type ManagedRuntime interface {
	UserRuntime
	// ReservedPorts identifies runtime-owned TCP ports that a listener must not use.
	// This admission check is independent of whether a VPN listener is already active.
	ReservedPorts() []int
	ApplyState(context.Context, *TCP) error
}

package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func validRecoveryImport(p *node.RecoveryImport) bool {
	if p.PolicyRevision < 0 || p.PolicyRevision == 0 && (p.ExpiresAt != nil || p.ExpiryEnforced) {
		return false
	}
	return p.ExpiresAt == nil || p.ExpiresAt.Year() >= 1 && p.ExpiresAt.Year() <= 9999
}

func freshControllerTime(utc time.Time) bool {
	return !utc.IsZero() && time.Since(utc).Abs() <= 120*time.Second
}

// The same protection applies to snapshot restore and creation on a fresh
// installation. Only a fenced, verified source can prove continuity of a
// finite policy. A clock correction cannot erase a prior expiry observation.
func recoveryProtection(p node.RecoveryImport, wasHeld, wasExpired bool, now time.Time, revision int64) (bool, int64) {
	expired := wasExpired || p.ExpiryEnforced || (p.ExpiresAt != nil && !now.IsZero() && !now.Before(*p.ExpiresAt))
	if expired {
		return true, revision
	}
	return wasHeld || p.ForceHold || p.ExpiresAt != nil && p.Continuity == nil, 0
}

// Called only after inserting a new user under the singleton revision lock.
// Check clock freshness after resolving retries, before committing any intent.
func applyRecoveryImport(ctx context.Context, tx pgx.Tx, c node.UserChange, revision int64) error {
	policy := *c.RecoveryImport
	now := time.Now().UTC()
	if proof := policy.Continuity; proof != nil {
		if !proof.SourceFenced || !proof.ClockSynchronized || !freshControllerTime(proof.ControllerUTC) {
			return node.ErrInvalid
		}
		if proof.ControllerUTC.After(now) {
			now = proof.ControllerUTC
		}
	}
	hold, expiry := recoveryProtection(policy, false, false, now, revision)
	_, err := tx.Exec(ctx, `UPDATE node_users SET policy_revision=$2,expires_at=$3,
 recovery_hold_id=CASE WHEN $4 THEN gen_random_uuid() END,
 recovery_hold_revision=CASE WHEN $4 THEN $2::bigint ELSE 0 END,
 expiry_enforced_revision=$5 WHERE name=$1`, c.Name, policy.PolicyRevision, policy.ExpiresAt, hold, expiry)
	if err != nil || expiry == 0 {
		return sanitized(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO node_access_policy_events(revision,name,policy_revision,credential_revision,enforced_at)
 VALUES($1,$2,$3,$1,$4)`, revision, c.Name, policy.PolicyRevision, now)
	return sanitized(err)
}

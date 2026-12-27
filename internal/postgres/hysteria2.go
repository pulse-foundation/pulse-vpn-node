package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func decodeHysteria2(raw []byte) (*node.Hysteria2Settings, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var settings node.Hysteria2Settings
	if json.Unmarshal(raw, &settings) != nil {
		return nil, node.ErrInvalid
	}
	return &settings, nil
}

func (s *Store) ChangeHysteria2(ctx context.Context, c node.Hysteria2Change) (node.Operation, error) {
	if !keyPattern.MatchString(c.Key) || c.ExpectedRevision < 1 || len(c.Credentials) > maxUsers ||
		c.Enabled && !node.ValidIP(c.IP) || !c.Enabled && (c.IP != "" || c.Credentials != nil) {
		return node.Operation{}, node.ErrInvalid
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return node.Operation{}, node.ErrInvalid
	}
	hash := sha256.Sum256(append([]byte("hysteria2:"), raw...))
	return s.change(ctx, c.Key, c.ExpectedRevision, hash, func(ctx context.Context, tx pgx.Tx, revision int64) error {
		var hasConnection bool
		var raw []byte
		if err := tx.QueryRow(ctx, "SELECT connection_initialized AND tcp_connection IS NOT NULL,hysteria2 FROM node_user_state WHERE singleton").Scan(&hasConnection, &raw); err != nil {
			return node.ErrUnavailable
		}
		if !hasConnection {
			return node.ErrConflict
		}
		settings, err := decodeHysteria2(raw)
		if err != nil {
			return err
		}
		if c.Enabled {
			if err := provisionHysteria2(ctx, tx, c.Credentials); err != nil {
				return err
			}
			if settings != nil && settings.Enabled && settings.IP != c.IP {
				return node.ErrConflict
			}
			if settings == nil {
				settings, err = node.NewHysteria2Settings(c.IP, time.Now())
				if err != nil {
					return err
				}
			}
			settings.IP = c.IP
			if err := settings.Validate(time.Now()); err != nil {
				return err
			}
		}
		if settings != nil {
			settings.Enabled = c.Enabled
			raw, err = json.Marshal(settings)
			if err != nil {
				return node.ErrUnavailable
			}
		}
		_, err = tx.Exec(ctx, "UPDATE node_user_state SET hysteria2=$1 WHERE singleton", raw)
		return sanitized(err)
	})
}

func provisionHysteria2(ctx context.Context, tx pgx.Tx, credentials []node.Hysteria2Credential) error {
	names, uuids, hashes := []string{}, []string{}, []string{}
	seen := map[string]bool{}
	for _, c := range credentials {
		hash, err := node.PasswordHash(c.Password)
		if err != nil || !namePattern.MatchString(c.Name) || !validUUID(c.UUID) || seen[c.Name] {
			return node.ErrInvalid
		}
		seen[c.Name] = true
		names = append(names, c.Name)
		uuids = append(uuids, c.UUID)
		hashes = append(hashes, hash)
	}
	tag, err := tx.Exec(ctx, `UPDATE node_users u SET hysteria2_password_hash=p.hash
 FROM unnest($1::text[],$2::text[],$3::text[]) p(name,uuid,hash)
 WHERE NOT u.deleted AND u.name=p.name AND u.uuid::text=p.uuid
 AND (u.hysteria2_password_hash IS NULL OR u.hysteria2_password_hash=p.hash)`, names, uuids, hashes)
	if err != nil {
		return sanitized(err)
	}
	if tag.RowsAffected() != int64(len(names)) {
		return node.ErrConflict
	}
	return checkHysteria2Credentials(ctx, tx)
}

func checkHysteria2Credentials(ctx context.Context, tx pgx.Tx) error {
	var missing bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM node_users WHERE NOT deleted AND hysteria2_password_hash IS NULL)").Scan(&missing); err != nil {
		return node.ErrUnavailable
	}
	if missing {
		return node.ErrConflict
	}
	return nil
}

// An indexed, fresh read rejects admission when SQL is unavailable or has
// advanced beyond the runtime's last verified policy.
func (s *Store) Hysteria2User(ctx context.Context, hash string) (node.ManagedUser, int64, error) {
	var user node.ManagedUser
	var revision int64
	err := s.pool.QueryRow(ctx, `SELECT s.revision,u.name,u.enabled,u.credential_revision,u.expires_at,u.expiry_enforced_revision,COALESCE(u.recovery_hold_id::text,'')
 FROM node_users u CROSS JOIN node_user_state s
 WHERE s.singleton AND NOT s.recovery_pending AND s.hysteria2->>'enabled'='true' AND NOT u.deleted AND u.hysteria2_password_hash=$1`, hash).Scan(&revision, &user.Name, &user.Enabled, &user.CredentialRevision, &user.ExpiresAt, &user.ExpiryEnforcedRevision, &user.RecoveryHoldID)
	return user, revision, sanitized(err)
}

func restoreHysteria2(version int, raw json.RawMessage, intent *RecoveryIntent) ([]byte, error) {
	if version < 10 && len(raw) > 0 && string(raw) != "null" || version >= 10 && len(raw) == 0 {
		return nil, node.ErrInvalid
	}
	settings, err := decodeHysteria2(raw)
	if err != nil {
		return nil, err
	}
	if intent != nil && intent.Hysteria2Enabled != nil {
		if settings == nil && *intent.Hysteria2Enabled {
			return nil, node.ErrInvalid
		}
		if settings != nil {
			settings.Enabled = *intent.Hysteria2Enabled
		}
	}
	if settings == nil {
		return nil, nil
	}
	if settings.Validate(time.Now()) != nil {
		return nil, node.ErrInvalid
	}
	if settings.Enabled && intent != nil && intent.Complete {
		for _, u := range intent.Users {
			if u.Hysteria2Password == "" {
				return nil, node.ErrInvalid
			}
		}
	}
	return json.Marshal(settings)
}

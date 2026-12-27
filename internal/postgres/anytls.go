package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

// Bind the password to a single UUID for the lifetime of the credential
// history. A rotation/deletion removes the original password, never its hash.
func setAnyTLS(ctx context.Context, tx pgx.Tx, name, uuid, password string) error {
	var hash string
	if password != "" {
		var err error
		hash, err = node.PasswordHash(password)
		if err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE node_user_credentials SET anytls_password_hash=NULLIF($3,'')
 WHERE uuid=$1 AND user_name=$2 AND NOT revoked
 AND (anytls_password_hash IS NULL OR anytls_password_hash=$3)`, uuid, name, hash)
	if err != nil {
		return sanitized(err)
	}
	if tag.RowsAffected() != 1 {
		return node.ErrConflict
	}
	_, err = tx.Exec(ctx, "UPDATE node_users SET anytls_password=NULLIF($2,'') WHERE name=$1", name, password)
	return sanitized(err)
}

func provisionAnyTLS(ctx context.Context, tx pgx.Tx, credentials []node.AnyTLSCredential) error {
	names, uuids, passwords, hashes := []string{}, []string{}, []string{}, []string{}
	seen := map[string]bool{}
	for _, c := range credentials {
		hash, err := node.PasswordHash(c.Password)
		if err != nil || !namePattern.MatchString(c.Name) || !validUUID(c.UUID) || seen[c.Name] {
			return node.ErrInvalid
		}
		seen[c.Name] = true
		names = append(names, c.Name)
		uuids = append(uuids, c.UUID)
		passwords = append(passwords, c.Password)
		hashes = append(hashes, hash)
	}
	tag, err := tx.Exec(ctx, `WITH issued AS (
 UPDATE node_user_credentials c SET anytls_password_hash=p.hash
 FROM unnest($1::text[],$2::text[],$3::text[],$4::text[]) p(name,uuid,password,hash)
 WHERE c.user_name=p.name AND c.uuid::text=p.uuid AND NOT c.revoked
 AND (c.anytls_password_hash IS NULL OR c.anytls_password_hash=p.hash)
 RETURNING c.user_name,c.uuid,p.password
 )
 UPDATE node_users u SET anytls_password=i.password FROM issued i
 WHERE NOT u.deleted AND u.name=i.user_name AND u.uuid=i.uuid
 AND (u.anytls_password IS NULL OR u.anytls_password=i.password)`, names, uuids, passwords, hashes)
	if err != nil {
		return sanitized(err)
	}
	if tag.RowsAffected() != int64(len(names)) {
		return node.ErrConflict
	}
	var missing bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM node_users WHERE NOT deleted AND anytls_password IS NULL)").Scan(&missing); err != nil {
		return node.ErrUnavailable
	}
	if missing {
		return node.ErrConflict
	}
	return nil
}

// Validate both protocol secrets after every mutation, including a legacy HY2
// request that might otherwise reuse a password already issued for AnyTLS.
func checkIndependentPasswords(ctx context.Context, tx pgx.Tx) error {
	var reused bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM node_users u JOIN node_user_credentials c
 ON c.anytls_password_hash=u.hysteria2_password_hash)`).Scan(&reused); err != nil {
		return node.ErrUnavailable
	}
	if reused {
		return node.ErrConflict
	}
	return nil
}

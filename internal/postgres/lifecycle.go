package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

// InitializeManaged performs a one-time import before the application starts its
// writer. A retained legacy file never overwrites managed keys, users or revocations.
func (s *Store) InitializeManaged(ctx context.Context, seed *node.VLESS) (node.UserSnapshot, error) {
	var users []node.User
	if seed != nil {
		if seed.Validate() != nil {
			return node.UserSnapshot{}, node.ErrInvalid
		}
		users = seed.Users
	}
	if _, err := s.Initialize(ctx, users); err != nil {
		return node.UserSnapshot{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return node.UserSnapshot{}, node.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	revision, _, err := lockState(ctx, tx)
	if err != nil {
		return node.UserSnapshot{}, node.ErrUnavailable
	}
	var imported bool
	if err = tx.QueryRow(ctx, "SELECT connection_initialized FROM node_user_state WHERE singleton").Scan(&imported); err != nil {
		return node.UserSnapshot{}, node.ErrUnavailable
	}
	if !imported {
		raw, err := encodeConnection(seed)
		if err != nil {
			return node.UserSnapshot{}, node.ErrInvalid
		}
		if _, err = tx.Exec(ctx, "UPDATE node_user_state SET connection_initialized=true,tcp_connection=$1 WHERE singleton", raw); err != nil {
			return node.UserSnapshot{}, node.ErrUnavailable
		}
	}
	result, err := snapshot(ctx, tx, revision)
	if err != nil {
		return result, err
	}
	if err = tx.Commit(ctx); err != nil {
		return node.UserSnapshot{}, node.ErrUnavailable
	}
	return result, nil
}

func (s *Store) CreateConnection(ctx context.Context, c node.ConnectionChange, validatePort func(int) error) (node.Operation, error) {
	return s.changeConnection(ctx, c.Key, c.ExpectedRevision, "connection:", c, func(_ context.Context, _ pgx.Tx, current *savedConnection) error {
		if err := validatePort(c.ListenPort); err != nil {
			return err
		}
		if current.Protocol != "" {
			settings, err := c.Transport.Settings()
			if err != nil {
				return err
			}
			if current.Protocol != node.ProtocolVLESS || current.VLESS.Port != c.ListenPort || current.VLESS.Transport != settings {
				return node.ErrConflict
			}
		}
		return current.selectVLESS(node.TCPChange{ListenPort: c.ListenPort, Transport: &c.Transport, Reality: &c.Reality})
	})
}

func (s *Store) ChangeTransport(ctx context.Context, c node.TransportChange, validatePort func(int) error) (node.Operation, error) {
	return s.changeConnection(ctx, c.Key, c.ExpectedRevision, "transport:", c, func(_ context.Context, _ pgx.Tx, current *savedConnection) error {
		if current.Protocol != node.ProtocolVLESS {
			return node.ErrConflict
		}
		if err := validatePort(current.VLESS.Port); err != nil {
			return err
		}
		return current.selectVLESS(node.TCPChange{Transport: &c.Transport})
	})
}

func (s *Store) ChangeTCP(ctx context.Context, c node.TCPChange, validatePort func(int) error) (node.Operation, error) {
	if err := c.Validate(); err != nil {
		return node.Operation{}, err
	}
	return s.changeConnection(ctx, c.Key, c.ExpectedRevision, "tcp:", c, func(ctx context.Context, tx pgx.Tx, current *savedConnection) error {
		if err := validatePort(c.ListenPort); err != nil {
			return err
		}
		if active := current.active(); active != nil && active.Port != c.ListenPort {
			return node.ErrConflict
		}
		if c.Protocol == node.ProtocolVLESS {
			return current.selectVLESS(c)
		}
		if err := current.selectAnyTLS(c); err != nil {
			return err
		}
		return provisionAnyTLS(ctx, tx, c.Credentials)
	})
}

func (s *Store) changeConnection(ctx context.Context, key string, expected int64, kind string, body any, change func(context.Context, pgx.Tx, *savedConnection) error) (node.Operation, error) {
	if !keyPattern.MatchString(key) || expected < 1 {
		return node.Operation{}, node.ErrInvalid
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return node.Operation{}, node.ErrInvalid
	}
	hash := sha256.Sum256(append([]byte(kind), raw...))
	return s.change(ctx, key, expected, hash, func(ctx context.Context, tx pgx.Tx, revision int64) error {
		var settings []byte
		var managed bool
		if err = tx.QueryRow(ctx, "SELECT connection_initialized,tcp_connection FROM node_user_state WHERE singleton").Scan(&managed, &settings); err != nil || !managed {
			return node.ErrUnavailable
		}
		current, err := decodeConnection(settings)
		if err != nil {
			return err
		}
		err = change(ctx, tx, &current)
		if err != nil {
			return err
		}
		if current.validate() != nil {
			return node.ErrInvalid
		}
		settings, err = json.Marshal(current)
		if err != nil {
			return node.ErrUnavailable
		}
		if _, err = tx.Exec(ctx, "UPDATE node_user_state SET revision=$1,tcp_connection=$2 WHERE singleton", revision, settings); err != nil {
			return node.ErrUnavailable
		}
		return nil
	})
}

func changeUser(ctx context.Context, tx pgx.Tx, c node.UserChange, revision int64) error {
	var identity, currentHash, currentPassword string
	var deleted bool
	err := tx.QueryRow(ctx, "SELECT uuid::text,deleted,COALESCE(hysteria2_password_hash,''),COALESCE(anytls_password,'') FROM node_users WHERE name=$1", c.Name).Scan(&identity, &deleted, &currentHash, &currentPassword)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return node.ErrUnavailable
	}
	if exists && c.RecoveryImport != nil {
		return node.ErrConflict
	}
	var hash string
	if c.Hysteria2Password != "" {
		hash, err = node.PasswordHash(c.Hysteria2Password)
		if err != nil {
			return err
		}
	}
	switch c.Kind {
	case "delete":
		if !exists {
			return node.ErrNotFound
		}
		if _, err = tx.Exec(ctx, "UPDATE node_users SET enabled=false,deleted=true,anytls_password=NULL WHERE name=$1", c.Name); err != nil {
			return sanitized(err)
		}
		_, err = tx.Exec(ctx, "UPDATE node_user_credentials SET revoked=true WHERE user_name=$1", c.Name)
		return sanitized(err)
	case "rotate":
		if !exists || deleted {
			return node.ErrNotFound
		}
	default:
		if exists && !deleted {
			if c.UUID != "" || c.AnyTLSPassword != "" || hash != "" && currentHash != "" && hash != currentHash {
				return node.ErrConflict
			}
			_, err = tx.Exec(ctx, "UPDATE node_users SET activation_revision=CASE WHEN NOT enabled AND $2 THEN $4 ELSE activation_revision END,enabled=$2,hysteria2_password_hash=COALESCE(hysteria2_password_hash,NULLIF($3,'')) WHERE name=$1", c.Name, c.Enabled, hash, revision)
			return sanitized(err)
		}
		if c.UUID == "" {
			return node.ErrInvalid
		}
	}
	var hy2Enabled, anytlsActive bool
	if err = tx.QueryRow(ctx, "SELECT COALESCE((hysteria2->>'enabled')::boolean,false),COALESCE(tcp_connection->>'protocol'='anytls',false) FROM node_user_state WHERE singleton").Scan(&hy2Enabled, &anytlsActive); err != nil {
		return node.ErrUnavailable
	}
	if hy2Enabled && hash == "" || anytlsActive && c.AnyTLSPassword == "" {
		return node.ErrInvalid
	}
	// A retry with the current UUID preserves the entire credential generation.
	if c.Kind == "rotate" && identity == c.UUID {
		if hash != "" && hash != currentHash || c.AnyTLSPassword != "" && c.AnyTLSPassword != currentPassword {
			return node.ErrConflict
		}
		return nil
	}
	if c.AnyTLSPassword != "" && currentHash != "" {
		digest, err := node.PasswordHash(c.AnyTLSPassword)
		if err != nil {
			return err
		}
		if digest == currentHash {
			return node.ErrConflict
		}
	}
	if hash != "" && hash == currentHash {
		return node.ErrConflict
	}
	// Credential history is never reused. Bound its growth rather than silently
	// forgetting revoked credentials or allowing an unbounded sweep snapshot.
	var count int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM node_user_credentials").Scan(&count); err != nil {
		return node.ErrUnavailable
	}
	if count >= 65536 {
		return node.ErrUnavailable
	}
	if !exists || deleted {
		if err = tx.QueryRow(ctx, "SELECT count(*) FROM node_users WHERE NOT deleted").Scan(&count); err != nil {
			return node.ErrUnavailable
		}
		if count >= maxUsers {
			return node.ErrInvalid
		}
	}
	var used bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM node_user_credentials WHERE uuid=$1)", c.UUID).Scan(&used); err != nil {
		return node.ErrUnavailable
	}
	if used {
		return node.ErrConflict
	}
	var entropy [16]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		return node.ErrUnavailable
	}
	runtimeName := "c_" + hex.EncodeToString(entropy[:])
	if exists {
		if _, err = tx.Exec(ctx, "UPDATE node_user_credentials SET revoked=true WHERE user_name=$1", c.Name); err != nil {
			return node.ErrUnavailable
		}
		if c.Kind == "rotate" {
			_, err = tx.Exec(ctx, "UPDATE node_users SET uuid=$2,credential_revision=$3 WHERE name=$1", c.Name, c.UUID, revision)
		} else {
			_, err = tx.Exec(ctx, "UPDATE node_users SET uuid=$2,enabled=$3,deleted=false,credential_revision=$4 WHERE name=$1", c.Name, c.UUID, c.Enabled, revision)
		}
	} else {
		_, err = tx.Exec(ctx, "INSERT INTO node_users(name,uuid,enabled,credential_revision) VALUES($1,$2,$3,$4)", c.Name, c.UUID, c.Enabled, revision)
	}
	if err != nil {
		return sanitized(err)
	}
	if _, err = tx.Exec(ctx, "UPDATE node_users SET hysteria2_password_hash=NULLIF($2,'') WHERE name=$1", c.Name, hash); err != nil {
		return sanitized(err)
	}
	_, err = tx.Exec(ctx, "INSERT INTO node_user_credentials(uuid,user_name,runtime_name) VALUES($1,$2,$3)", c.UUID, c.Name, runtimeName)
	if err != nil {
		return sanitized(err)
	}
	return setAnyTLS(ctx, tx, c.Name, c.UUID, c.AnyTLSPassword)
}

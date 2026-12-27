package postgres

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

func hySecret(seed byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{seed}, 32))
}

func TestHysteria2MigrationProvisionAndRestore(t *testing.T) {
	ctx := t.Context()
	s, _ := openTestStore(t)
	migrateFixture(t, s, 9)
	v, err := connectionRequest(1, "create").NewSettings()
	if err != nil {
		t.Fatal("missing test settings")
	}
	v.Port = 19092 // Valid before schema 10 and still usable with HY2.
	raw, _ := json.Marshal(v)
	_, err = s.pool.Exec(ctx, `UPDATE node_user_state SET initialized=true,connection_initialized=true,revision=1,vless_connection=$1`, raw)
	if err != nil {
		t.Fatal("schema9 setup failed")
	}
	if _, err = s.pool.Exec(ctx, `INSERT INTO node_users(name,uuid,enabled) VALUES('alice','f47ac10b-58cc-4372-a567-0e02b2c3d479',true);
 INSERT INTO node_user_credentials(uuid,user_name,runtime_name) SELECT uuid,name,name FROM node_users;
 INSERT INTO node_traffic_totals(user_name,upload_bytes,download_bytes) VALUES('alice',300,450)`); err != nil {
		t.Fatal("schema9 data failed")
	}
	if err = s.Migrate(ctx); err != nil {
		t.Fatal("upgrade failed")
	}
	snap, err := s.Snapshot(ctx)
	if err != nil || snap.Connection.Port != 19092 || snap.Hysteria2 != nil || len(snap.Users) != 1 || snap.Users[0].Hysteria2PasswordHash != "" {
		t.Fatal("upgrade modified intent")
	}
	c := node.Hysteria2Change{Key: "enable", ExpectedRevision: 1, Enabled: true, IP: "192.0.2.1", Credentials: []node.Hysteria2Credential{{Name: "alice", UUID: testUUID, Password: hySecret(1)}, {Name: "missing", UUID: testUUID, Password: hySecret(2)}}}
	if _, err = s.ChangeHysteria2(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("unknown user accepted")
	}
	snap, err = s.Snapshot(ctx)
	if err != nil || snap.Revision != 1 || snap.Users[0].Hysteria2PasswordHash != "" {
		t.Fatal("incomplete transaction persisted")
	}
	c.Credentials = c.Credentials[:1]
	op, err := s.ChangeHysteria2(ctx, c)
	if err != nil || op.Revision != 2 {
		t.Fatal("provision failed")
	}
	if replay, err := s.ChangeHysteria2(ctx, c); err != nil || replay != op {
		t.Fatal("idempotent replay failed")
	}
	hash, _ := node.PasswordHash(hySecret(1))
	if u, rev, err := s.Hysteria2User(ctx, hash); err != nil || rev != 2 || u.Name != "alice" {
		t.Fatal("missing authenticated identity")
	}
	c.Credentials[0].Password = hySecret(2)
	if _, err = s.ChangeHysteria2(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("replayed changed credential")
	}
	c.Key = "change"
	c.ExpectedRevision = 2
	if _, err = s.ChangeHysteria2(ctx, c); !errors.Is(err, node.ErrConflict) {
		t.Fatal("implicit rotation accepted")
	}
	if _, err = s.Change(ctx, node.UserChange{Key: "rotate", Kind: "rotate", Name: "alice", ExpectedRevision: 2, UUID: "b47ac10b-58cc-4372-a567-0e02b2c3d479"}); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("rotation without password accepted")
	}
	backup, err := s.ExportBackup(ctx)
	if err != nil || backup.SchemaVersion != BackupSchemaVersion || bytes.Contains(backup.Users, []byte(hySecret(1))) || !bytes.Contains(backup.Users, []byte(hash)) {
		t.Fatal("backup credential mismatch")
	}
	for _, enabled := range []bool{false, true} {
		target, _ := testStore(t)
		intent := &RecoveryIntent{Complete: true, Hysteria2Enabled: &enabled, Users: []RecoveryUser{{Name: "alice", Enabled: true, UUID: testUUID, Hysteria2Password: hySecret(1)}}}
		if _, err = target.RestoreBackup(ctx, backup, intent); err != nil {
			t.Fatal("restore failed")
		}
		state, err := target.Snapshot(ctx)
		if err != nil || state.Connection.Port != 19092 || state.Hysteria2 == nil || state.Hysteria2.Enabled != enabled || state.Users[0].Hysteria2PasswordHash != hash {
			t.Fatal("restored state mismatch")
		}
		totals, err := target.TrafficTotals(ctx)
		if err != nil || totals.Users[0].UploadBytes != 300 || totals.Users[0].DownloadBytes != 450 {
			t.Fatal("lost totals")
		}
	}
	invalid, _ := testStore(t)
	if _, err = invalid.RestoreBackup(ctx, backup, &RecoveryIntent{Complete: true, Users: []RecoveryUser{{Name: "alice", Enabled: true, UUID: testUUID}}}); err == nil {
		t.Fatal("accepted missing intent password")
	}
	var state map[string]any
	_ = json.Unmarshal(backup.State, &state)
	saved := state["hysteria2"]
	delete(state, "hysteria2")
	backup.State, _ = json.Marshal(state)
	if _, err = invalid.RestoreBackup(ctx, backup, nil); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("accepted schema 11 without hysteria2 state")
	}
	state["hysteria2"] = saved
	state["hysteria2"].(map[string]any)["caPrivateKey"] = "invalid"
	backup.State, _ = json.Marshal(state)
	if _, err = invalid.RestoreBackup(ctx, backup, nil); err == nil {
		t.Fatal("accepted damaged CA")
	}
}

func TestHysteria2TrafficGenerations(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	if _, err := s.Initialize(ctx, []node.User{{Name: "alice", UUID: testUUID}}); err != nil {
		t.Fatal("seed failed")
	}
	if _, err := s.StartTraffic(ctx, "vless"); err != nil {
		t.Fatal("missing VLESS source")
	}
	if err := s.StartHysteria2Traffic(ctx, "hy"); err != nil {
		t.Fatal("missing HY2 source")
	}
	now := time.Now().UTC()
	v := traffic.Snapshot{Generation: "vless", Sequence: 1, ObservedAt: now, Connections: []traffic.Connection{{User: "alice", ID: "one", StartedAt: now, Upload: 20, Download: 12}}}
	b := traffic.Hysteria2Batch{Generation: "hy", Sequence: 1, ObservedAt: now, Users: map[string]traffic.Hysteria2Total{"alice": {UploadBytes: 5, DownloadBytes: 100}}}
	if _, err := s.ApplyTraffic(ctx, v); err != nil {
		t.Fatal("missing VLESS observation")
	}
	if err := s.ApplyHysteria2Traffic(ctx, b); err != nil {
		t.Fatal("missing HY2 observation")
	}
	if err := s.ApplyHysteria2Traffic(ctx, b); err != nil {
		t.Fatal("replay failed")
	}
	v.Sequence++
	v.Connections[0].Upload += 10
	if _, err := s.ApplyTraffic(ctx, v); err != nil {
		t.Fatal("VLESS checkpoint lost")
	}
	totals, err := s.TrafficTotals(ctx)
	if err != nil || totals.AccountingSequence != 3 || totals.Users[0].UploadBytes != 35 || totals.Users[0].DownloadBytes != 112 || totals.Users[0].Hysteria2.UploadBytes != 5 || totals.Users[0].Hysteria2.DownloadBytes != 100 {
		t.Fatal("combined totals incorrect")
	}
	if err = s.StartHysteria2Traffic(ctx, "hy-next"); err != nil {
		t.Fatal("restart failed")
	}
	if err = s.ApplyHysteria2Traffic(ctx, b); !errors.Is(err, node.ErrConflict) {
		t.Fatal("retired generation accepted")
	}
	b.Generation = "hy-next"
	b.Sequence = 2
	if err = s.ApplyHysteria2Traffic(ctx, b); !errors.Is(err, node.ErrConflict) {
		t.Fatal("sequence gap accepted")
	}
	b.Sequence = 1
	if err = s.ApplyHysteria2Traffic(ctx, b); err != nil {
		t.Fatal("restart sample failed")
	}
	backup, err := s.ExportBackup(ctx)
	if err != nil {
		t.Fatal("backup failed")
	}
	target, _ := testStore(t)
	if _, err = target.RestoreBackup(ctx, backup, nil); err != nil {
		t.Fatal("restore failed")
	}
	totals, err = target.TrafficTotals(ctx)
	if err != nil || totals.AccountingSequence != 0 || totals.Users[0].UploadBytes != 40 || totals.Users[0].DownloadBytes != 212 {
		t.Fatal("restore double counted or lost totals")
	}
}

func TestHysteria2BackupFieldPresence(t *testing.T) {
	for _, version := range []int{10, 11} {
		if _, err := restoreHysteria2(version, nil, nil); !errors.Is(err, node.ErrInvalid) {
			t.Fatal("missing Hysteria 2 state accepted")
		}
		raw, err := restoreHysteria2(version, json.RawMessage("null"), nil)
		if err != nil || raw != nil {
			t.Fatal("explicit null rejected")
		}
	}
}

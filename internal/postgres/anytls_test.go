package postgres

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func TestAnyTLSIntentAndRecovery(t *testing.T) {
	ctx := t.Context()
	s, dsn := testStore(t)
	v, err := connectionRequest(1, "raw").NewSettings()
	if err != nil {
		t.Fatal(err)
	}
	v.Users = []node.User{{Name: "alice", UUID: testUUID}}
	if _, err = s.InitializeManaged(ctx, v); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Change(ctx, node.UserChange{Key: "disable", ExpectedRevision: 1, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	change := node.TCPChange{Protocol: "anytls", Key: "tls", ExpectedRevision: 2, IP: "192.0.2.1", ListenPort: 8443}
	if _, err = s.ChangeTCP(ctx, change, allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("missing disabled credential accepted")
	}
	change.Credentials = []node.AnyTLSCredential{{Name: "alice", UUID: testUUID, Password: hySecret(1)}}
	op, err := s.ChangeTCP(ctx, change, allowPort)
	if err != nil || op.Revision != 3 {
		t.Fatal("AnyTLS activation failed")
	}
	if retry, err := s.ChangeTCP(ctx, change, allowPort); err != nil || retry != op {
		t.Fatal("idempotency lost")
	}
	change.Credentials[0].Password = hySecret(2)
	if _, err = s.ChangeTCP(ctx, change, allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("changed replay accepted")
	}
	if _, err = s.ChangeTransport(ctx, xhttpRequest(3, "legacy"), allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("legacy transport replaced AnyTLS")
	}
	change.Credentials = nil
	change.Key = "different"
	change.ExpectedRevision = 3
	change.IP = "192.0.2.2"
	if _, err = s.ChangeTCP(ctx, change, allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("active IP changed")
	}
	before, err := s.Snapshot(ctx)
	if err != nil || before.Connection.AnyTLS == nil || before.Users[0].Enabled || before.Users[0].CredentialRevision != 1 || before.Users[0].UUID != testUUID {
		t.Fatal("access policy changed")
	}
	if _, err = s.Change(ctx, node.UserChange{Key: "enable", ExpectedRevision: 3, Name: "alice", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	active, err := restarted.InitializeManaged(ctx, v)
	if err != nil || !reflect.DeepEqual(before.Connection, active.Connection) || active.Active()[0].AnyTLSPassword != hySecret(1) || active.Active()[0].Activation != 4 {
		t.Fatal("lost AnyTLS on restart")
	}
	rotated := node.UserChange{Kind: "rotate", Key: "rotate", Name: "alice", UUID: "b47ac10b-58cc-4372-a567-0e02b2c3d479", ExpectedRevision: 4}
	if _, err = s.Change(ctx, rotated); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("missing active password")
	}
	rotated.AnyTLSPassword = hySecret(1)
	if _, err = s.Change(ctx, rotated); !errors.Is(err, node.ErrConflict) {
		t.Fatal("reused password")
	}
	rotated.AnyTLSPassword = hySecret(2)
	if _, err = s.Change(ctx, rotated); err != nil {
		t.Fatal("rotation failed")
	}
	backup, err := s.ExportBackup(ctx)
	if err != nil || bytes.Contains(backup.Users, []byte(hySecret(1))) || !bytes.Contains(backup.Users, []byte(hySecret(2))) || bytes.Contains(backup.Credentials, []byte(hySecret(2))) {
		t.Fatal("backup credential lifecycle invalid")
	}
	intent := &RecoveryIntent{Complete: true, Users: []RecoveryUser{{Name: "alice", Enabled: true, UUID: rotated.UUID, AnyTLSPassword: hySecret(1)}}}
	target, _ := testStore(t)
	if _, err = target.RestoreBackup(ctx, backup, intent); !errors.Is(err, node.ErrConflict) {
		t.Fatal("recovered retired secret")
	}
	intent.Users[0].AnyTLSPassword = hySecret(2)
	result, err := target.RestoreBackup(ctx, backup, intent)
	if err != nil {
		t.Fatal("recovery failed")
	}
	restored, err := target.Snapshot(ctx)
	if err != nil || !reflect.DeepEqual(before.Connection, restored.Connection) || restored.Active()[0].AnyTLSPassword != hySecret(2) {
		t.Fatal("lost active trust or credentials")
	}
	body, _ := json.Marshal(restored.Users)
	if bytes.Contains(body, []byte(hySecret(2))) {
		t.Fatal("password exposed in user DTO")
	}
	raw := node.TransportInput{Type: "raw"}
	if _, err = target.ChangeTCP(ctx, node.TCPChange{Key: "back", ExpectedRevision: result.Revision, Protocol: "vless", ListenPort: 8443, Transport: &raw}, allowPort); err != nil {
		t.Fatal("rollback failed")
	}
	back, err := target.Snapshot(ctx)
	if err != nil || !reflect.DeepEqual(v.TCP().VLESS, back.Connection.VLESS) || back.Active()[0].UUID != rotated.UUID {
		t.Fatal("rollback changed VLESS material or access")
	}
	retry := node.UserChange{Kind: "rotate", Key: "retry-vless", Name: "alice", UUID: rotated.UUID, ExpectedRevision: back.Revision}
	retry.AnyTLSPassword = hySecret(1)
	if _, err = target.Change(ctx, retry); !errors.Is(err, node.ErrConflict) {
		t.Fatal("accepted a different inactive AnyTLS password")
	}
	retry.AnyTLSPassword = ""
	op, err = target.Change(ctx, retry)
	if err != nil || op.Revision != back.Revision+1 {
		t.Fatal("current UUID rotation without inactive AnyTLS password failed")
	}
	if replay, err := target.Change(ctx, retry); err != nil || replay != op {
		t.Fatal("rotation replay changed the operation")
	}
	after, err := target.Snapshot(ctx)
	if err != nil || after.Revision != op.Revision || after.Users[0].CredentialRevision != back.Users[0].CredentialRevision {
		t.Fatal("current UUID rotation changed the credential generation")
	}
	change.Key = "return"
	change.ExpectedRevision = after.Revision
	if _, err = target.ChangeTCP(ctx, change, allowPort); err != nil {
		t.Fatal("reactivation with new IP failed")
	}
	next, err := target.Snapshot(ctx)
	if err != nil || next.Connection.AnyTLS.IP != change.IP || next.Connection.AnyTLS.CACertificate != before.Connection.AnyTLS.CACertificate || next.Active()[0].AnyTLSPassword != hySecret(2) {
		t.Fatal("reactivation changed the IP, anchor or retained password")
	}
	if _, err = target.Change(ctx, node.UserChange{Key: "delete", Kind: "delete", Name: "alice", ExpectedRevision: next.Revision}); err != nil {
		t.Fatal("deletion failed")
	}
	backup, err = target.ExportBackup(ctx)
	if err != nil || bytes.Contains(backup.Users, []byte(hySecret(2))) {
		t.Fatal("deleted password retained")
	}
}

func TestAnyTLSFirstConnectionAndIndependentCredentials(t *testing.T) {
	s, _ := testStore(t)
	ctx := t.Context()
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	change := node.TCPChange{Protocol: "anytls", Key: "tls", ExpectedRevision: 1, IP: "2001:db8::1", ListenPort: 8443}
	if _, err := s.ChangeTCP(ctx, change, allowPort); err != nil {
		t.Fatal("idle creation failed")
	}
	user := node.UserChange{Key: "add", ExpectedRevision: 2, UUID: testUUID, Enabled: true, Name: "alice", AnyTLSPassword: hySecret(1), Hysteria2Password: hySecret(1)}
	if _, err := s.Change(ctx, user); !errors.Is(err, node.ErrConflict) {
		t.Fatal("shared secrets accepted")
	}
	user.Hysteria2Password = hySecret(2)
	if _, err := s.Change(ctx, user); err != nil {
		t.Fatal("add failed")
	}
	if _, err := s.ChangeHysteria2(ctx, node.Hysteria2Change{Key: "hy", ExpectedRevision: 3, Enabled: true, IP: change.IP}); err != nil {
		t.Fatal("HY2 enable failed")
	}
	retry := node.UserChange{Kind: "rotate", Key: "retry", ExpectedRevision: 4, UUID: testUUID, Name: "alice"}
	retry.Hysteria2Password = user.Hysteria2Password
	if _, err := s.Change(ctx, retry); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("accepted missing active AnyTLS password")
	}
	retry.AnyTLSPassword = user.AnyTLSPassword
	retry.Hysteria2Password = ""
	if _, err := s.Change(ctx, retry); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("accepted missing active HY2 password")
	}
	retry.Hysteria2Password = hySecret(3)
	if _, err := s.Change(ctx, retry); !errors.Is(err, node.ErrConflict) {
		t.Fatal("accepted a different active HY2 password")
	}
	retry.Hysteria2Password = user.Hysteria2Password
	if _, err := s.Change(ctx, retry); err != nil {
		t.Fatal("rejected matching active credentials")
	}
	raw := connectionRequest(5, "vless")
	request := node.TCPChange{Protocol: "vless", Key: "first", ExpectedRevision: 5, ListenPort: 8443, Transport: &raw.Transport}
	if _, err := s.ChangeTCP(ctx, request, allowPort); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("missing REALITY accepted")
	}
	request.Reality = &raw.Reality
	if _, err := s.ChangeTCP(ctx, request, allowPort); err != nil {
		t.Fatal("VLESS creation failed")
	}
	snap, err := s.Snapshot(ctx)
	if err != nil || snap.Connection.VLESS == nil || snap.Hysteria2 == nil || !snap.Hysteria2.Enabled || snap.Active()[0].UUID != testUUID {
		t.Fatal("initial VLESS lost access or UDP")
	}
	if _, err := s.ChangeHysteria2(ctx, node.Hysteria2Change{Key: "disable-hy", ExpectedRevision: snap.Revision}); err != nil {
		t.Fatal("HY2 disable failed")
	}
	retry.Key = "retry-inactive"
	retry.ExpectedRevision = snap.Revision + 1
	retry.AnyTLSPassword = ""
	retry.Hysteria2Password = hySecret(3)
	if _, err := s.Change(ctx, retry); !errors.Is(err, node.ErrConflict) {
		t.Fatal("accepted a different inactive HY2 password")
	}
	retry.Hysteria2Password = ""
	if _, err := s.Change(ctx, retry); err != nil {
		t.Fatal("rejected current UUID without inactive passwords")
	}
	after, err := s.Snapshot(ctx)
	if err != nil || after.Users[0].Hysteria2PasswordHash != snap.Users[0].Hysteria2PasswordHash || after.Users[0].CredentialRevision != snap.Users[0].CredentialRevision {
		t.Fatal("current UUID rotation changed the retained HY2 credential")
	}
}

func TestSchema10MigrationAndRecovery(t *testing.T) {
	ctx := t.Context()
	source, _ := openTestStore(t)
	migrateFixture(t, source, 10)
	v, err := connectionRequest(1, "vless").NewSettings()
	if err != nil {
		t.Fatal(err)
	}
	v.Transport = node.ConnectionTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}
	settings, _ := json.Marshal(v)
	if _, err = source.pool.Exec(ctx, "UPDATE node_user_state SET initialized=true,connection_initialized=true,revision=1,vless_connection=$1", settings); err != nil {
		t.Fatal("schema 10 fixture failed")
	}
	if err = source.Migrate(ctx); err != nil {
		t.Fatal("schema 10 upgrade failed")
	}
	state, err := source.Snapshot(ctx)
	if err != nil || !reflect.DeepEqual(state.Connection, v.TCP()) {
		t.Fatal("migration changed existing VLESS")
	}
	backup, err := source.ExportBackup(ctx)
	if err != nil {
		t.Fatal("backup failed")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(backup.State, &fields) != nil {
		t.Fatal("invalid snapshot")
	}
	fields["connection_settings"] = settings
	backup.State, _ = json.Marshal(fields)
	backup.SchemaVersion = 10
	dest, _ := testStore(t)
	if _, err = dest.RestoreBackup(ctx, backup, nil); err != nil {
		t.Fatal("schema 10 restore failed")
	}
	restored, err := dest.Snapshot(ctx)
	if err != nil || !reflect.DeepEqual(restored.Connection, v.TCP()) {
		t.Fatal("restored VLESS changed")
	}
}

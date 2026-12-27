package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func xhttpRequest(revision int64, key string) node.TransportChange {
	return node.TransportChange{Key: key, ExpectedRevision: revision, Transport: node.TransportInput{Type: "xhttp", Mode: "auto", Path: "/test/"}}
}

func TestUpgradeAndRestoreRAW(t *testing.T) {
	for _, idle := range []bool{false, true} {
		s, _ := openTestStore(t)
		migrateFixture(t, s, 7)
		ctx := context.Background()
		var legacy *node.VLESS
		var settings []byte
		if !idle {
			var err error
			legacy, err = connectionRequest(1, "create").NewSettings()
			if err != nil {
				t.Fatal(err)
			}
			legacy.Listen = "127.0.0.1"
			legacy.Transport = node.ConnectionTransport{}
			settings, _ = json.Marshal(legacy)
		}
		if _, err := s.pool.Exec(ctx, "UPDATE node_user_state SET initialized=true,connection_initialized=true,revision=1,connection_settings=$1 WHERE singleton", settings); err != nil {
			t.Fatal(err)
		}
		var old json.RawMessage
		if err := s.pool.QueryRow(ctx, "SELECT to_jsonb(s) FROM node_user_state s").Scan(&old); err != nil {
			t.Fatal(err)
		}
		if legacy != nil {
			legacy.Transport = legacy.EffectiveTransport()
		}
		for range 2 {
			if err := s.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			snapshot, err := s.InitializeManaged(ctx, nil)
			if err != nil || !reflect.DeepEqual(snapshot.Connection, legacy.TCP()) || snapshot.Revision != 1 {
				t.Fatal("migration changed existing RAW or idle state")
			}
		}
		backup, err := s.ExportBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		backup.SchemaVersion = 7
		backup.State = old
		target, _ := testStore(t)
		if _, err = target.RestoreBackup(ctx, backup, nil); err != nil {
			t.Fatal(err)
		}
		snapshot, err := target.Snapshot(ctx)
		if err != nil || !reflect.DeepEqual(snapshot.Connection, legacy.TCP()) {
			t.Fatal("restore changed legacy RAW or idle state")
		}
	}
}

func TestTransportDurableIntentAndRollback(t *testing.T) {
	s, dsn := testStore(t)
	ctx := t.Context()
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeTransport(ctx, xhttpRequest(1, "idle"), allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("transport change without connection")
	}
	raw := connectionRequest(1, "raw")
	if _, err := s.CreateConnection(ctx, raw, allowPort); err != nil {
		t.Fatal(err)
	}
	before, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	change := xhttpRequest(2, "change")
	op, err := s.ChangeTransport(ctx, change, allowPort)
	if err != nil || op.Revision != 3 {
		t.Fatal("XHTTP change failed")
	}
	restarted, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	snapshot, err := restarted.InitializeManaged(ctx, nil)
	want := *before.Connection
	copySettings := *want.VLESS
	want.VLESS = &copySettings
	want.VLESS.Transport, err = change.Transport.Settings()
	if err != nil || !reflect.DeepEqual(snapshot.Connection, &want) {
		t.Fatal("changed connection identity or lost queued transport")
	}
	if replay, err := restarted.ChangeTransport(ctx, change, allowPort); err != nil || replay != op {
		t.Fatal("replay changed operation")
	}
	modified := change
	modified.Transport.Path = "/other/"
	if _, err := restarted.ChangeTransport(ctx, modified, allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("reused key for changed request")
	}
	if _, err := restarted.CreateConnection(ctx, connectionRequest(3, "legacy"), allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("creation overwrote transport")
	}
	if _, err := restarted.ChangeTransport(ctx, xhttpRequest(2, "stale"), allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("stale revision accepted")
	}
	if _, err := s.Change(ctx, node.UserChange{Key: "add", ExpectedRevision: 3, Name: "alice", UUID: testUUID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordApply(ctx, 3, "reload failed"); err != nil {
		t.Fatal(err)
	}
	rollback := node.TransportChange{Key: "rollback", ExpectedRevision: 4, Transport: raw.Transport}
	if _, err := s.ChangeTransport(ctx, rollback, allowPort); err != nil {
		t.Fatal("rollback blocked after failed apply")
	}
	restored, err := s.Snapshot(ctx)
	if err != nil || restored.Revision != 5 || !reflect.DeepEqual(restored.Connection, before.Connection) || len(restored.Users) != 1 || restored.Users[0].UUID != testUUID {
		t.Fatal("rollback lost keys or users")
	}
}

func TestCreateXHTTPAndRestore(t *testing.T) {
	ctx := t.Context()
	s, _ := testStore(t)
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	create := connectionRequest(1, "create")
	create.Transport = xhttpRequest(1, "").Transport
	if _, err := s.CreateConnection(ctx, create, allowPort); err != nil {
		t.Fatal(err)
	}
	before, err := s.Snapshot(ctx)
	if err != nil || before.Connection.VLESS.Transport.Type != "xhttp" {
		t.Fatal("created wrong transport")
	}
	backup, err := s.ExportBackup(ctx)
	if err != nil || backup.SchemaVersion != BackupSchemaVersion {
		t.Fatal("export failed")
	}
	var state map[string]json.RawMessage
	if json.Unmarshal(backup.State, &state) != nil || state["connection_settings"] == nil || state["vless_connection"] != nil {
		t.Fatal("internal column leaked into backup format")
	}
	var old []byte
	var pgErr *pgconn.PgError
	if err := s.pool.QueryRow(ctx, "SELECT connection_settings FROM node_user_state WHERE singleton").Scan(&old); !errors.As(err, &pgErr) || pgErr.Code != "42703" {
		t.Fatal("legacy reader could load XHTTP as RAW")
	}
	target, _ := testStore(t)
	if _, err = target.RestoreBackup(ctx, backup, nil); err != nil {
		t.Fatal(err)
	}
	restored, err := target.Snapshot(ctx)
	if err != nil || !reflect.DeepEqual(restored.Connection, before.Connection) {
		t.Fatal("restore lost XHTTP settings")
	}
	backup.SchemaVersion = 7
	invalid, _ := testStore(t)
	if _, err = invalid.RestoreBackup(ctx, backup, nil); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("accepted downgraded backup")
	}
}

func TestSchema8MigrationAndRestore(t *testing.T) {
	ctx := t.Context()
	s, _ := openTestStore(t)
	migrateFixture(t, s, 8)
	raw, err := connectionRequest(1, "raw").NewSettings()
	if err != nil {
		t.Fatal(err)
	}
	legacy := *raw
	legacy.Transport = node.ConnectionTransport{}
	for _, enabled := range []bool{true, false} {
		payload, _ := json.Marshal(map[string]any{"schemaVersion": 1, "rawId": "raw", "raw": legacy, "xhttp": map[string]any{"id": "xhttp", "enabled": enabled}})
		if _, err := s.pool.Exec(ctx, "UPDATE node_user_state SET initialized=true,connection_initialized=true,revision=1,connection_endpoints=$1 WHERE singleton", payload); err != nil {
			t.Fatal(err)
		}
		var state json.RawMessage
		if err := s.pool.QueryRow(ctx, "SELECT to_jsonb(s) FROM node_user_state s").Scan(&state); err != nil {
			t.Fatal(err)
		}
		migrationErr := s.Migrate(ctx)
		if (migrationErr != nil) != enabled {
			t.Fatal("migration did not respect XHTTP state")
		}
		if enabled {
			var enabledAfterFailure bool
			if err := s.pool.QueryRow(ctx, "SELECT connection_endpoints #> '{xhttp,enabled}' = 'true'::jsonb FROM node_user_state WHERE singleton").Scan(&enabledAfterFailure); err != nil || !enabledAfterFailure {
				t.Fatal("failed migration did not preserve schema 8")
			}
			if _, err := restoreConnection(8, nil, payload); err == nil {
				t.Fatal("restored active schema 8")
			}
			continue
		}
		snapshot, err := s.Snapshot(ctx)
		if err != nil || !reflect.DeepEqual(snapshot.Connection, raw.TCP()) {
			t.Fatal("migration lost RAW settings")
		}
		backup, err := s.ExportBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		backup.SchemaVersion = 8
		backup.State = state
		target, _ := testStore(t)
		if _, err = target.RestoreBackup(ctx, backup, nil); err != nil {
			t.Fatal(err)
		}
		restored, err := target.Snapshot(ctx)
		if err != nil || !reflect.DeepEqual(restored.Connection, raw.TCP()) {
			t.Fatal("restore lost RAW settings")
		}
	}
}

func TestXHTTPAndRotationShareRevision(t *testing.T) {
	ctx := context.Background()
	s, _ := testStore(t)
	seed, err := connectionRequest(1, "raw").NewSettings()
	if err != nil {
		t.Fatal(err)
	}
	seed.Users = []node.User{{Name: "alice", UUID: testUUID}}
	if _, err = s.InitializeManaged(ctx, seed); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	wg.Go(func() { _, err := s.ChangeTransport(ctx, xhttpRequest(1, "enable"), allowPort); results <- err })
	wg.Go(func() {
		_, err := s.Change(ctx, node.UserChange{Kind: "rotate", Key: "rotate", ExpectedRevision: 1, Name: "alice", UUID: "b47ac10b-58cc-4372-a567-0e02b2c3d479"})
		results <- err
	})
	wg.Wait()
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, node.ErrConflict) || b == nil && errors.Is(a, node.ErrConflict)) {
		t.Fatal("rotation and endpoint change both accepted or failed")
	}
	snap, err := s.Snapshot(ctx)
	if err != nil || snap.Revision != 2 || (snap.Connection.VLESS.Transport.Type == "xhttp") != (snap.Users[0].UUID == testUUID) {
		t.Fatal("inconsistent mutation result")
	}
}

func TestConnectionReplayBeforePortReservation(t *testing.T) {
	ctx := context.Background()
	s, dsn := testStore(t)
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	raw := connectionRequest(1, "raw")
	enable := xhttpRequest(2, "enable")
	manager := node.NewUserManager(s, &portRuntime{})
	first, err := manager.CreateConnection(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.ChangeTransport(ctx, enable)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	manager = node.NewUserManager(restarted, &portRuntime{port: raw.ListenPort}, raw.ListenPort)
	if got, err := manager.CreateConnection(ctx, raw); err != nil || got != first {
		t.Fatal("controller reservation blocked RAW replay")
	}
	if got, err := manager.ChangeTransport(ctx, enable); err != nil || got != second {
		t.Fatal("management reservation blocked XHTTP replay")
	}
	changed := enable
	changed.Transport.Path = "/changed/"
	if _, err := manager.ChangeTransport(ctx, changed); !errors.Is(err, node.ErrConflict) {
		t.Fatal("changed key payload did not conflict")
	}
	changed = xhttpRequest(second.Revision, "fresh")
	if _, err := manager.ChangeTransport(ctx, changed); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("fresh activation used reserved port")
	}
	if _, err := manager.CreateConnection(ctx, connectionRequest(second.Revision, "fresh-raw")); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("fresh RAW create used reserved controller port")
	}
	snapshot, err := restarted.Snapshot(ctx)
	if err != nil || snapshot.Revision != second.Revision || snapshot.Connection.VLESS.Transport.Type != "xhttp" {
		t.Fatal("replay or rejection changed desired state")
	}

}

type portRuntime struct {
	node.UserRuntime
	port int
}

func (r *portRuntime) ReservedPorts() []int                        { return []int{r.port} }
func (r *portRuntime) ApplyState(context.Context, *node.TCP) error { return nil }

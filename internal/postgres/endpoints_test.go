package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"testing"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func xhttpRequest(revision int64, key string, enabled bool) node.XHTTPChange {
	return node.XHTTPChange{Key: key, ExpectedRevision: revision, Enabled: enabled, ListenPort: 8444, Transport: node.XHTTPTransport{Type: "xhttp", Mode: "auto", Path: "/test/"}}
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
			settings, _ = json.Marshal(legacy)
		}
		if _, err := s.pool.Exec(ctx, "UPDATE node_user_state SET initialized=true,connection_initialized=true,revision=1,connection_settings=$1 WHERE singleton", settings); err != nil {
			t.Fatal(err)
		}
		var old json.RawMessage
		if err := s.pool.QueryRow(ctx, "SELECT to_jsonb(s) FROM node_user_state s").Scan(&old); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := s.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			snapshot, err := s.InitializeManaged(ctx, nil)
			if err != nil || !reflect.DeepEqual(snapshot.Connection, legacy) || snapshot.Revision != 1 {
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
		if err != nil || !reflect.DeepEqual(snapshot.Connection, legacy) {
			t.Fatal("restore changed legacy RAW or idle state")
		}
	}
}

func TestXHTTPDurableIntentAndRecovery(t *testing.T) {
	s, dsn := testStore(t)
	ctx := context.Background()
	if _, err := s.InitializeManaged(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeXHTTP(ctx, xhttpRequest(1, "idle", true), allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("accepted XHTTP without RAW")
	}
	if _, err := s.CreateConnection(ctx, connectionRequest(1, "raw"), allowPort); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeXHTTP(ctx, xhttpRequest(2, "absent", false), allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("disabled missing endpoint")
	}
	enable := xhttpRequest(2, "enable", true)
	op, err := s.ChangeXHTTP(ctx, enable, allowPort)
	if err != nil || op.Revision != 3 {
		t.Fatal("XHTTP creation failed")
	}
	// Simulate process loss after SQL commit and before the reconciler runs.
	restarted, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	snapshot, err := restarted.InitializeManaged(ctx, nil)
	if err != nil || snapshot.Connection.XHTTP == nil || !snapshot.Connection.XHTTP.Enabled {
		t.Fatal("lost queued topology")
	}
	if replay, err := restarted.ChangeXHTTP(ctx, enable, allowPort); err != nil || replay != op {
		t.Fatal("replay changed operation")
	}
	enable.Enabled = false
	if _, err := restarted.ChangeXHTTP(ctx, enable, allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("reused key for changed request")
	}
	if _, err := restarted.CreateConnection(ctx, connectionRequest(3, "legacy"), allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("legacy creation overwrote endpoints")
	}
	change := xhttpRequest(3, "change", true)
	change.ListenPort = 9444
	if _, err := s.ChangeXHTTP(ctx, change, allowPort); !errors.Is(err, node.ErrConflict) {
		t.Fatal("changed live listener address")
	}
	for _, enabled := range []bool{false, true} {
		if _, err := s.ChangeXHTTP(ctx, xhttpRequest(snapshot.Revision, "toggle-"+strconv.FormatInt(snapshot.Revision, 10), enabled), allowPort); err != nil {
			t.Fatal(err)
		}
		next, err := s.Snapshot(ctx)
		if err != nil || next.Connection.XHTTP.Enabled != enabled || !reflect.DeepEqual(next.Connection.XHTTP.Reality, snapshot.Connection.XHTTP.Reality) {
			t.Fatal("toggle changed XHTTP material")
		}
		snapshot = next
		if !enabled {
			if _, err := s.CreateConnection(ctx, connectionRequest(snapshot.Revision, "disabled-xhttp"), allowPort); !errors.Is(err, node.ErrConflict) {
				t.Fatal("legacy creation overwrote disabled XHTTP")
			}
			for _, port := range []int{8444, 9444} {
				again := xhttpRequest(snapshot.Revision, "rapid-enable", true)
				again.ListenPort = port
				if port == 9444 {
					again.Transport.Path = "/next/"
				}
				if _, err := s.ChangeXHTTP(ctx, again, allowPort); !errors.Is(err, node.ErrConflict) {
					t.Fatal("superseded pending disable")
				}
			}
			if err := s.RecordApply(ctx, snapshot.Revision, ""); err != nil {
				t.Fatal(err)
			}
		}
		backup, err := s.ExportBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		target, _ := testStore(t)
		if _, err = target.RestoreBackup(ctx, backup, nil); err != nil {
			t.Fatal(err)
		}
		restored, err := target.Snapshot(ctx)
		if err != nil || !reflect.DeepEqual(restored.Connection, snapshot.Connection) {
			t.Fatal("restore lost endpoint settings")
		}
		backup.SchemaVersion = 7
		invalid, _ := testStore(t)
		if _, err = invalid.RestoreBackup(ctx, backup, nil); !errors.Is(err, node.ErrInvalid) {
			t.Fatal("accepted downgraded backup")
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
	wg.Go(func() { _, err := s.ChangeXHTTP(ctx, xhttpRequest(1, "enable", true), allowPort); results <- err })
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
	if err != nil || snap.Revision != 2 || (snap.Connection.XHTTP != nil) != (snap.Users[0].UUID == testUUID) {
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
	enable := xhttpRequest(2, "enable", true)
	manager := node.NewUserManager(s, &portRuntime{})
	first, err := manager.CreateConnection(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.ChangeXHTTP(ctx, enable)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	manager = node.NewUserManager(restarted, &portRuntime{port: raw.ListenPort}, enable.ListenPort)
	if got, err := manager.CreateConnection(ctx, raw); err != nil || got != first {
		t.Fatal("controller reservation blocked RAW replay")
	}
	if got, err := manager.ChangeXHTTP(ctx, enable); err != nil || got != second {
		t.Fatal("management reservation blocked XHTTP replay")
	}
	changed := enable
	changed.Transport.Path = "/changed/"
	if _, err := manager.ChangeXHTTP(ctx, changed); !errors.Is(err, node.ErrConflict) {
		t.Fatal("changed key payload did not conflict")
	}
	changed = xhttpRequest(second.Revision, "fresh", true)
	if _, err := manager.ChangeXHTTP(ctx, changed); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("fresh activation used reserved port")
	}
	if _, err := manager.CreateConnection(ctx, connectionRequest(second.Revision, "fresh-raw")); !errors.Is(err, node.ErrInvalid) {
		t.Fatal("fresh RAW create used reserved controller port")
	}
	snapshot, err := restarted.Snapshot(ctx)
	if err != nil || snapshot.Revision != second.Revision || !snapshot.Connection.XHTTP.Enabled {
		t.Fatal("replay or rejection changed desired state")
	}
	changed.Enabled = false
	if _, err := manager.ChangeXHTTP(ctx, changed); err != nil {
		t.Fatal("reserved port prevented withdrawal")
	}
}

type portRuntime struct {
	node.UserRuntime
	port int
}

func (r *portRuntime) ReservedPorts() []int                          { return []int{r.port} }
func (r *portRuntime) ApplyState(context.Context, *node.VLESS) error { return nil }

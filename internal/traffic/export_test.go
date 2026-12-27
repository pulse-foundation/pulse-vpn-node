package traffic

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestExportSnapshotNeverReadsDatabase(t *testing.T) {
	activity := time.Date(2026, 10, 30, 12, 0, 2, 0, time.UTC)
	store := &memoryStore{committed: Totals{Users: []UserTotal{{Name: "alice", UploadBytes: 9007199254740993, LastActivityAt: &activity}}}}
	c, err := NewCollector(sourceFunc(func(context.Context) ([]Connection, error) { return nil, nil }), store)
	if err != nil {
		t.Fatal(err)
	}
	if c.ExportSnapshot() != nil {
		t.Fatal("invented initial traffic")
	}
	c.step(context.Background())
	store.readFail = true
	first := c.ExportSnapshot()
	if first == nil || first.Users[0].UploadBytes != 9007199254740993 {
		t.Fatal("no cached durable totals")
	}
	first.Users[0].UploadBytes = 0
	if c.ExportSnapshot().Users[0].UploadBytes != 9007199254740993 {
		t.Fatal("caller mutated cache")
	}
	*first.Users[0].LastActivityAt = time.Time{}
	if got := c.ExportSnapshot().Users[0].LastActivityAt; got == nil || got.IsZero() {
		t.Fatal("caller mutated cached activity timestamp")
	}
	c.source = sourceFunc(func(context.Context) ([]Connection, error) { return nil, errors.New("unavailable") })
	c.step(context.Background())
	if c.ExportSnapshot() != nil {
		t.Fatal("database outage must omit snapshot, not break heartbeat")
	}
}

func TestExportHysteria2Freshness(t *testing.T) {
	for _, tc := range []struct {
		name              string
		vless, hy         time.Duration
		missingVLESS      bool
		wantHY, wantStale bool
	}{
		{"stale VLESS", 12 * time.Second, 0, false, true, true},
		{"expired HY2", 0, 9 * time.Second, false, false, false},
		{"HY2 before VLESS", 0, 0, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				hyTime := now.Add(-tc.hy)
				db := &memoryStore{committed: Totals{AccountingEpoch: "test", AccountingSequence: 1, Hysteria2Generation: "hy", Hysteria2Sequence: 1, Hysteria2ObservedAt: &hyTime, Users: []UserTotal{{Name: "alice", UploadBytes: 12, Hysteria2: &Hysteria2Total{UploadBytes: 7}}}}}
				db.startFail = tc.missingVLESS
				db.observationOffset = -tc.vless
				c, err := NewCollector(sourceFunc(func(context.Context) ([]Connection, error) { return nil, nil }), db)
				if err != nil {
					t.Fatal(err)
				}
				c.WithHysteria2(func() Hysteria2Online {
					return Hysteria2Online{Generation: "hy", Sequence: 1, Sessions: map[string]int{"alice": 1}}
				})
				c.step(t.Context())
				if tc.hy > 0 {
					// Expire only the cached HY2 sample while a VLESS poll remains fresh.
					time.Sleep(2 * time.Second)
				}
				got := c.ExportSnapshot()
				if got == nil || got.Stale != tc.wantStale || (got.Users[0].Hysteria2 != nil) != tc.wantHY || got.Users[0].UploadBytes != 12 {
					t.Fatal("heartbeat used the wrong source freshness")
				}
				if (got.Hysteria2ObservedAt != nil) != tc.wantHY {
					t.Fatal("wrong HY2 timestamp availability")
				}
				if tc.wantHY && (got.Users[0].Hysteria2.OnlineSessions != 1 || !got.ObservedAt.Equal(hyTime) || !got.Hysteria2ObservedAt.Equal(hyTime)) {
					t.Fatal("fresh HY2 totals or observation time missing")
				}
				if got.Hysteria2ObservedAt != nil {
					*got.Hysteria2ObservedAt = time.Time{}
					if !c.ExportSnapshot().Hysteria2ObservedAt.Equal(hyTime) {
						t.Fatal("caller mutated the HY2 timestamp")
					}
				}
			})
		})
	}
}

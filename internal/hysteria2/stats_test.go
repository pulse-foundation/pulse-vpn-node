package hysteria2

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

type batchStore struct {
	batches []traffic.Hysteria2Batch
}

func (s *batchStore) StartHysteria2Traffic(context.Context, string) error { return nil }
func (s *batchStore) ApplyHysteria2Traffic(_ context.Context, b traffic.Hysteria2Batch) error {
	s.batches = append(s.batches, b)
	if len(s.batches) == 1 {
		return errors.New("uncertain commit")
	}
	return nil
}

func TestCollectorRetainsUnacknowledgedBatch(t *testing.T) {
	var clears atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "synthetic-secret" {
			http.Error(w, "denied", 401)
			return
		}
		switch r.URL.Path {
		case "/online":
			fmt.Fprint(w, `{"live":1}`)
		case "/traffic":
			if r.URL.Query().Get("clear") != "1" {
				http.Error(w, "missing clear", 400)
				return
			}
			if clears.Add(1) == 1 {
				fmt.Fprint(w, `{"live":{"tx":12,"rx":6},"closed":{"tx":8,"rx":3}}`)
				return
			}
			fmt.Fprint(w, `{}`)
		}
	}))
	defer server.Close()
	store := &batchStore{}
	r := &registry{sessions: map[string]*session{"live": {name: "alice"}, "closed": {name: "alice"}, "old": {name: "bob"}}}
	var online traffic.Hysteria2Online
	c := &collector{registry: r, store: store, stats: stats{client: server.Client(), address: strings.TrimPrefix(server.URL, "http://"), secret: "synthetic-secret"}, generation: "test", publish: func(v traffic.Hysteria2Online) { online = v }}
	if c.poll(t.Context()) == nil || online.Sequence != 0 {
		t.Fatal("reported uncertain commit")
	}
	if c.poll(t.Context()) != nil || clears.Load() != 1 || store.batches[1].Sequence != 1 || store.batches[1].Users["alice"] != (traffic.Hysteria2Total{UploadBytes: 20, DownloadBytes: 9, OnlineSessions: 1}) {
		t.Fatal("retry changed batch or missed attribution")
	}
	if online.Sessions["alice"] != 1 || online.Sequence != 1 {
		t.Fatal("online status not tied to committed batch")
	}
	if c.poll(t.Context()) != nil || len(r.sessions) != 1 || r.sessions["live"] == nil || clears.Load() != 2 {
		t.Fatal("historical IDs retained or live ID removed")
	}
}

func TestRecentlyAdmittedSessionSurvivesEmptyOnline(t *testing.T) {
	now := time.Now()
	r := &registry{sessions: map[string]*session{"new": {name: "alice", admitted: now}}}
	r.attribute(now, nil, nil, map[string]traffic.Hysteria2Total{})
	if len(r.sessions) != 1 {
		t.Fatal("early empty online removed live admission")
	}
}

func TestClosedSessionRetainsFinalBytesWithoutKick(t *testing.T) {
	now := time.Now()
	r := &registry{sessions: map[string]*session{"old": {name: "alice", admitted: now}, "pending": {name: "alice", admitted: now}}}
	r.attribute(now, map[string]int{"old": 1}, nil, map[string]traffic.Hysteria2Total{})
	totals := map[string]traffic.Hysteria2Total{}
	r.attribute(now.Add(time.Second), nil, map[string]counters{"old": {Tx: 13}}, totals)
	if totals["alice"].UploadBytes != 13 || r.sessions["old"] != nil || r.sessions["pending"] == nil {
		t.Fatal("closed and pending admissions were not distinguished")
	}
}

func TestTrafficBetweenOnlinePolls(t *testing.T) {
	now := time.Now()
	r := &registry{sessions: map[string]*session{
		"short":   {name: "alice", admitted: now},
		"late":    {name: "alice", admitted: now},
		"pending": {name: "alice", admitted: now},
	}}
	// Both sessions started after the first /online read. The first
	// traffic sample alone cannot prove that either session has closed.
	first := map[string]traffic.Hysteria2Total{}
	r.attribute(now, nil, map[string]counters{"short": {Tx: 8}, "late": {Rx: 9}}, first)
	if len(r.sessions) != 3 || first["alice"].UploadBytes != 8 || first["alice"].DownloadBytes != 9 {
		t.Fatal("first traffic lost or admission removed before a subsequent online read")
	}
	second := map[string]traffic.Hysteria2Total{}
	r.attribute(now.Add(time.Second), map[string]int{"late": 1}, map[string]counters{"short": {Rx: 4}}, second)
	if second["alice"].DownloadBytes != 4 || second["alice"].OnlineSessions != 1 {
		t.Fatal("final bytes or online session lost")
	}
	ids := r.update(node.UserSnapshot{Revision: 2})
	if len(ids) != 2 || !slices.Contains(ids, "late") || !slices.Contains(ids, "pending") {
		t.Fatal("revocation included a closed ID or omitted a live or pending admission")
	}
}

func TestStopFlushesPendingAndFinalTraffic(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/online":
			fmt.Fprint(w, `{"live":1}`)
		case "/traffic":
			if reads.Add(1) == 1 {
				fmt.Fprint(w, `{"live":{"tx":12,"rx":6}}`)
				return
			}
			fmt.Fprint(w, `{"live":{"tx":8,"rx":4}}`)
		}
	}))
	defer server.Close()
	store := &batchStore{}
	c := &collector{registry: &registry{sessions: map[string]*session{"live": {name: "alice"}}}, store: store, stats: stats{client: server.Client(), address: strings.TrimPrefix(server.URL, "http://")}, generation: "test", publish: func(traffic.Hysteria2Online) {}}
	if c.poll(t.Context()) == nil {
		t.Fatal("expected uncertain first commit")
	}
	stopped := make(chan struct{})
	close(stopped)
	p := &process{collector: c, done: make(chan struct{}), cancel: func() {}, collected: stopped}
	p.stop(t.Context())
	if reads.Load() != 2 || len(store.batches) != 3 || store.batches[0].Sequence != 1 || store.batches[1].Sequence != 1 || store.batches[2].Sequence != 2 || store.batches[1].Users["alice"].UploadBytes != 12 || store.batches[2].Users["alice"].UploadBytes != 8 {
		t.Fatal("missing or repeated shutdown batch")
	}
}

func TestLoopbackPortsAvoidDesiredVLESS(t *testing.T) {
	for _, port := range []int{19091, 19092, 19093, 19094} {
		r := New("", "", nil, []int{19090, 19093})
		auth, stats := r.addresses(port)
		if auth == "" || stats == "" || auth == stats {
			t.Fatal("missing separate HY2 ports")
		}
		for _, address := range []string{auth, stats} {
			if address == fmt.Sprintf("127.0.0.1:%d", port) || address == "127.0.0.1:19093" {
				t.Fatal("conflicting loopback port")
			}
		}
	}
}

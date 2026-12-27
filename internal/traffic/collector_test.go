package traffic

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryStore struct {
	mu                sync.Mutex
	sequence          int64
	samples           []Snapshot
	startFail         bool
	writeFail         bool
	readFail          bool
	committed         Totals
	replay            bool
	observationOffset time.Duration
	unrated           []string
}

func (s *memoryStore) StartTraffic(context.Context, string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.startFail {
		return 0, errors.New("private database detail")
	}
	return s.sequence, nil
}
func (s *memoryStore) ApplyTraffic(_ context.Context, sample Snapshot) (*CommittedObservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.samples = append(s.samples, sample)
	if s.writeFail {
		return nil, errors.New("private write detail")
	}
	if s.replay {
		return nil, nil
	}
	sample.ObservedAt = sample.ObservedAt.Add(s.observationOffset)
	s.sequence = sample.Sequence
	s.committed.VLESSGeneration = sample.Generation
	s.committed.VLESSSequence = sample.Sequence
	s.committed.ObservedAt = &sample.ObservedAt
	s.committed.AccountingSequence++
	users := make([]string, 0, len(s.committed.Users))
	for _, user := range s.committed.Users {
		users = append(users, user.Name)
	}
	return &CommittedObservation{Snapshot: sample, Users: users, UnratedUsers: append([]string(nil), s.unrated...), AccountingEpoch: s.committed.AccountingEpoch, AccountingSequence: s.committed.AccountingSequence}, nil
}
func (s *memoryStore) TrafficTotals(context.Context) (Totals, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readFail {
		return Totals{}, errors.New("private database detail")
	}
	return s.committed, nil
}

type sourceFunc func(context.Context) ([]Connection, error)

func (f sourceFunc) Traffic(ctx context.Context) ([]Connection, error) { return f(ctx) }

func TestCollectorRetriesPersistenceWithCumulativeCounters(t *testing.T) {
	store := &memoryStore{startFail: true}
	var calls int
	source := sourceFunc(func(context.Context) ([]Connection, error) {
		calls++
		return []Connection{{ID: "one", User: "alice", Upload: int64(calls * 1000)}}, nil
	})
	c, err := NewCollector(source, store)
	if err != nil {
		t.Fatal(err)
	}
	c.step(context.Background())
	if calls != 0 {
		t.Fatal("source polled before generation registered")
	}
	store.startFail = false
	store.writeFail = true
	c.step(context.Background())
	v, err := c.View(context.Background())
	if err != nil || v.State != "degraded" || !v.Stale || strings.Contains(v.Error, "private") {
		t.Fatal("failed collection not safely exposed")
	}
	store.writeFail = false
	c.step(context.Background())
	if len(store.samples) != 2 || store.samples[1].Connections[0].Upload != 2000 || store.samples[1].Sequence <= store.samples[0].Sequence || store.samples[1].Generation != store.samples[0].Generation {
		t.Fatal("retry must use ordered cumulative observations in same generation")
	}
	v, err = c.View(context.Background())
	if err != nil || v.State != "collecting" || v.Stale || v.ObservedAt == nil {
		t.Fatal("successful collection unavailable")
	}
	for range 3 {
		if _, err = c.View(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal("API read triggered collection")
	}
}

func TestCollectorSourceFailurePreservesLastCommittedTime(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	store := &memoryStore{sequence: 10, committed: Totals{ObservedAt: &old}}
	c, err := NewCollector(sourceFunc(func(context.Context) ([]Connection, error) { return nil, errors.New("secret source detail") }), store)
	if err != nil {
		t.Fatal(err)
	}
	c.step(context.Background())
	v, err := c.View(context.Background())
	if err != nil || !v.Stale || v.State != "degraded" || !v.ObservedAt.Equal(old) || len(store.samples) != 0 {
		t.Fatal("source failure altered durable snapshot")
	}
	store.readFail = true
	if _, err = c.View(context.Background()); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("database failure must be sanitized and not return zeros")
	}
}

func TestCollectorLifetimeAndConcurrentReads(t *testing.T) {
	store := &memoryStore{}
	entered := make(chan struct{})
	c, err := NewCollector(sourceFunc(func(ctx context.Context) ([]Connection, error) { close(entered); <-ctx.Done(); return nil, ctx.Err() }), store)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("collection did not start")
	}
	for range 100 {
		if _, err := c.View(ctx); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("collector failed to join")
	}
}

func TestNewCoreGetsDistinctGeneration(t *testing.T) {
	a, _ := NewCollector(nil, nil)
	b, _ := NewCollector(nil, nil)
	if a.generation == b.generation || len(a.generation) != 32 {
		t.Fatal("generation is not unique")
	}
}

type changingSource struct {
	generation string
	swap       bool
}

func (s *changingSource) TrafficGeneration() string { return s.generation }
func (s *changingSource) Traffic(context.Context) ([]Connection, error) {
	if s.swap {
		s.generation = "replacement"
		s.swap = false
	}
	return []Connection{{ID: "one", User: "alice", Upload: 12}}, nil
}

func TestCollectorFencesReplacement(t *testing.T) {
	src := &changingSource{generation: "first"}
	db := &memoryStore{committed: Totals{Users: []UserTotal{{Name: "alice"}}}}
	c, err := NewCollector(src, db)
	if err != nil {
		t.Fatal(err)
	}
	c.step(t.Context())
	src.swap = true
	c.step(t.Context())
	if len(db.samples) != 1 || db.samples[0].Generation != "first" {
		t.Fatal("cross-generation observation committed")
	}
	c.step(t.Context())
	if len(db.samples) != 2 || db.samples[1].Generation != "replacement" || c.ExportSnapshot().Users[0].Live.UploadBytesPerSecond != nil {
		t.Fatal("replacement reused old rate or checkpoint")
	}
}

func TestDisabledHysteria2History(t *testing.T) {
	db := &memoryStore{committed: Totals{Hysteria2Disabled: true, Users: []UserTotal{{Name: "alice", Hysteria2: &Hysteria2Total{UploadBytes: 20, DownloadBytes: 30}}}}}
	c, err := NewCollector(sourceFunc(func(context.Context) ([]Connection, error) { return nil, nil }), db)
	if err != nil {
		t.Fatal(err)
	}
	online := Hysteria2Online{}
	c.WithHysteria2(func() Hysteria2Online { return online })
	view, err := c.View(t.Context())
	if err != nil || view.Users[0].Hysteria2 != nil {
		t.Fatal("unconfirmed disable invented zero sessions")
	}
	online.Disabled = true
	view, err = c.View(t.Context())
	if err != nil || view.Users[0].Hysteria2 == nil || *view.Users[0].Hysteria2 != (Hysteria2Total{UploadBytes: 20, DownloadBytes: 30}) {
		t.Fatal("disabled subtotal missing")
	}
}

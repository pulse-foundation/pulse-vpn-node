package traffic

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"sync"
	"time"
)

type View struct {
	vlessObservedAt *time.Time
	Totals
	Approximate         bool   `json:"approximate"`
	PollIntervalSeconds int    `json:"pollIntervalSeconds"`
	State               string `json:"state"`
	Stale               bool   `json:"stale"`
	Error               string `json:"error,omitempty"`
}

// Collector has one application-owned Run loop. Persistence owns every counter
// baseline for durable totals; failed or ambiguous commits never advance an
// in-memory byte total. Ephemeral rates use only confirmed observations.
type Collector struct {
	online      func() Hysteria2Online
	source      Source
	store       Store
	generation  string
	sequence    int64
	initialized bool
	mu          sync.RWMutex
	state       string
	exported    *View
	previous    *CommittedObservation
	live        *liveObservation
}

// NewCollector must follow a confirmed new owned child start, never an unverified
// adoption or an agent-only restart of the same child. No PID is used as identity.
func NewCollector(source Source, store Store) (*Collector, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, errors.New("cannot initialize traffic generation")
	}
	return &Collector{source: source, store: store, generation: hex.EncodeToString(nonce[:]), state: "starting"}, nil
}

func (c *Collector) WithHysteria2(online func() Hysteria2Online) {
	c.online = online
}

func (c *Collector) Run(ctx context.Context) {
	for ctx.Err() == nil {
		c.step(ctx)
		timer := time.NewTimer(PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *Collector) step(ctx context.Context) {
	err := c.collect(ctx)
	c.mu.Lock()
	c.state = "collecting"
	if err != nil {
		c.state = "degraded"
		c.previous = nil
		c.live = nil
	}
	c.mu.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	view, readErr := c.View(readCtx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.exported = nil
	if readErr != nil {
		c.previous = nil
		c.live = nil
	}
	if readErr == nil && view.ObservedAt != nil {
		c.exported = &view
	}
}

// ExportSnapshot is a cached, bounded read: database failure cannot delay the
// independent heartbeat loop. The observation time remains the last committed time.
func (c *Collector) ExportSnapshot() *View {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.exported == nil {
		return nil
	}
	copy := *c.exported
	copy.Totals = cloneTotals(copy.Totals)
	copy.Stale = observationStale(copy.vlessObservedAt)
	if source, ok := c.source.(interface{ TrafficGeneration() string }); ok && (source.TrafficGeneration() != copy.VLESSGeneration) {
		copy.State = "degraded"
		copy.Error = "traffic collection unavailable"
	}
	hyExpired := copy.Hysteria2ObservedAt != nil && observationStale(copy.Hysteria2ObservedAt)
	if hyExpired {
		copy.Hysteria2ObservedAt = nil
	}
	for i := range copy.Users {
		if copy.Stale || copy.State == "degraded" {
			copy.Users[i].Live = nil
		}
		if hyExpired {
			copy.Users[i].Hysteria2 = nil
		}
	}

	return &copy
}

func (c *Collector) collect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if source, ok := c.source.(interface{ TrafficGeneration() string }); ok {
		generation := source.TrafficGeneration()
		if generation == "" {
			return errors.New("traffic source unavailable")
		}
		if c.generation != generation {
			c.mu.Lock()
			c.previous = nil
			c.live = nil
			c.mu.Unlock()
			c.generation = generation
			c.initialized = false
		}
	}
	if !c.initialized {
		sequence, err := c.store.StartTraffic(ctx, c.generation)
		if err != nil {
			return err
		}
		c.sequence = sequence
		c.initialized = true
	}
	readCtx, cancelRead := context.WithTimeout(ctx, 3*time.Second)
	connections, err := c.source.Traffic(readCtx)
	cancelRead()
	if err != nil {
		return err
	}
	if source, ok := c.source.(interface{ TrafficGeneration() string }); ok && source.TrafficGeneration() != c.generation {
		return errors.New("traffic source changed during collection")
	}
	if c.sequence == math.MaxInt64 || len(connections) > MaxConnections {
		return errors.New("traffic observation limit exceeded")
	}
	c.sequence++
	observation, err := c.store.ApplyTraffic(ctx, Snapshot{Generation: c.generation, Sequence: c.sequence, ObservedAt: time.Now().UTC(), Connections: connections})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if observation == nil {
		c.previous = nil
		c.live = nil
		return nil
	}
	c.live = observeLive(observation, c.previous)
	baseline := *observation
	baseline.Connections = append([]Connection(nil), observation.Connections...)
	c.previous = &baseline
	return nil
}

// View reads bounded durable totals, without contacting the core. An unavailable
// database is an error, never a synthetic zero. Collection faults leave VPN service running.
func (c *Collector) View(ctx context.Context) (View, error) {
	totals, err := c.store.TrafficTotals(ctx)
	if err != nil {
		return View{}, errors.New("traffic statistics unavailable")
	}
	c.mu.RLock()
	state := c.state
	if source, ok := c.source.(interface{ TrafficGeneration() string }); ok && (source.TrafficGeneration() != totals.VLESSGeneration) {
		state = "degraded"
	}
	totals = cloneTotals(totals)
	var online Hysteria2Online
	if c.online != nil {
		online = c.online()
	}
	hyFresh := online.Disabled && totals.Hysteria2Disabled || online.Generation != "" && online.Generation == totals.Hysteria2Generation && online.Sequence == totals.Hysteria2Sequence && !observationStale(totals.Hysteria2ObservedAt)
	for i := range totals.Users {
		totals.Users[i].Live = nil
		if !hyFresh {
			totals.Users[i].Hysteria2 = nil
		} else if hy := totals.Users[i].Hysteria2; hy != nil {
			hy.OnlineSessions = online.Sessions[totals.Users[i].Name]
		}
		if live := c.live; live != nil && state != "degraded" && !observationStale(&live.observedAt) && live.epoch == totals.AccountingEpoch && live.generation == totals.VLESSGeneration && live.sequence == totals.VLESSSequence {
			user, ok := live.users[totals.Users[i].Name]
			if ok {
				totals.Users[i].Live = cloneLive(&user)
			}
		}
	}
	c.mu.RUnlock()
	vlessObservedAt := totals.ObservedAt
	if hy := totals.Hysteria2ObservedAt; hy != nil && (vlessObservedAt == nil || hy.After(*vlessObservedAt)) {
		totals.ObservedAt = hy
	}
	if !hyFresh || online.Disabled {
		totals.Hysteria2ObservedAt = nil
	}
	view := View{Totals: totals, vlessObservedAt: vlessObservedAt, Approximate: true, PollIntervalSeconds: int(PollInterval / time.Second), State: state,
		Stale: observationStale(vlessObservedAt)}
	if state == "degraded" {
		view.Error = "traffic collection unavailable"
	}
	return view, nil
}

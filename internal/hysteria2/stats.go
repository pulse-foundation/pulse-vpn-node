package hysteria2

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

type stats struct {
	client  *http.Client
	secret  string
	address string
}

var errStats = errors.New("Hysteria 2 stats unavailable")

func (s stats) request(ctx context.Context, method, path string, body []byte, result any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+s.address+path, bytes.NewReader(body))
	if err != nil {
		return errStats
	}
	req.Header.Set("Authorization", s.secret)
	res, err := s.client.Do(req)
	if err != nil {
		return errStats
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errStats
	}
	if result == nil {
		return nil
	}
	const maxBytes = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil || len(raw) > maxBytes || json.Unmarshal(raw, result) != nil {
		return errStats
	}
	return nil
}

func (s stats) kick(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	body, err := json.Marshal(ids)
	if err != nil {
		return errStats
	}
	return s.request(ctx, http.MethodPost, "/kick", body, nil)
}

func (s stats) online(ctx context.Context) (map[string]int, error) {
	var online map[string]int
	if err := s.request(ctx, http.MethodGet, "/online", nil, &online); err != nil || online == nil {
		return nil, errStats
	}
	return online, nil
}

type counters struct {
	Tx int64 `json:"tx"`
	Rx int64 `json:"rx"`
}

type collector struct {
	stats      stats
	registry   *registry
	store      traffic.Hysteria2Store
	generation string
	sequence   int64
	started    bool
	pending    *traffic.Hysteria2Batch
	publish    func(traffic.Hysteria2Online)
}

// An uncertain commit retains the exact batch and its sequence. A lost
// /traffic?clear=1 response cannot be recovered and is reported as a gap.
func (c *collector) poll(ctx context.Context) error {
	if !c.started {
		if err := c.store.StartHysteria2Traffic(ctx, c.generation); err != nil {
			return err
		}
		c.started = true
	}
	if c.pending == nil {
		observed := time.Now()
		online, err := c.stats.online(ctx)
		if err != nil {
			return err
		}
		var values map[string]counters
		if err = c.stats.request(ctx, http.MethodGet, "/traffic?clear=1", nil, &values); err != nil || values == nil {
			slog.Warn("Hysteria 2 traffic gap after destructive read")
			return errStats
		}
		c.sequence++
		batch := traffic.Hysteria2Batch{Generation: c.generation, Sequence: c.sequence, ObservedAt: observed.UTC(), Users: map[string]traffic.Hysteria2Total{}}
		c.registry.attribute(observed, online, values, batch.Users)
		c.pending = &batch
	}
	if err := c.store.ApplyHysteria2Traffic(ctx, *c.pending); err != nil {
		return err
	}
	counts := map[string]int{}
	for name, u := range c.pending.Users {
		counts[name] = u.OnlineSessions
	}
	c.publish(traffic.Hysteria2Online{Generation: c.generation, Sequence: c.sequence, Sessions: counts})
	c.pending = nil
	return nil
}

// A retry only commits the previous destructive read. Once acknowledged,
// drain the counters accumulated since then within the same shutdown budget.
func (c *collector) finish(ctx context.Context) error {
	if c.pending != nil {
		if err := c.poll(ctx); err != nil {
			return err
		}
	}
	return c.poll(ctx)
}

func (r *registry) attribute(observed time.Time, online map[string]int, values map[string]counters, users map[string]traffic.Hysteria2Total) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, session := range r.sessions {
		value := values[id]
		count := online[id]
		// /online precedes /traffic. First traffic alone may belong to a
		// session that connected between reads. Only a later empty /online
		// proves closure. Unobserved admissions retain the auth/idle grace.
		hasTraffic := value != (counters{})
		if count == 0 && (session.observed || !hasTraffic && observed.Sub(session.admitted) > 45*time.Second) {
			delete(r.sessions, id)
		}
		if count == 0 && !hasTraffic {
			continue
		}
		session.observed = true
		u := users[session.name]
		u.UploadBytes += value.Tx
		u.DownloadBytes += value.Rx
		u.OnlineSessions += count
		users[session.name] = u
	}
}

func (c *collector) run(ctx context.Context) {
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := c.poll(attempt)
		cancel()
		if err != nil {
			c.publish(traffic.Hysteria2Online{})
		}
		timer := time.NewTimer(traffic.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

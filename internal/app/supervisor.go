package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

// A managed node keeps its API, policy writer and telemetry independent of
// the Mihomo process. Only this loop starts or stops the child.
type managedChild struct {
	node.Runtime
	users      node.ManagedRuntime
	source     traffic.Source
	generation string
	started    time.Time
}

type supervisor struct {
	adapter node.Core
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.RWMutex
	child   *managedChild
}

func supervise(ctx context.Context, adapter node.Core) *supervisor {
	ctx, cancel := context.WithCancel(ctx)
	s := &supervisor{adapter: adapter, cancel: cancel, done: make(chan struct{})}
	go s.run(ctx)
	return s
}

func (s *supervisor) run(ctx context.Context) {
	defer close(s.done)
	delay := time.Second
	for ctx.Err() == nil {
		child, err := s.start(ctx)
		if err == nil {
			s.mu.Lock()
			s.child = child
			s.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-child.Done():
			}
			s.mu.Lock()
			s.child = nil
			s.mu.Unlock()
			if time.Since(child.started) > time.Minute {
				delay = time.Second
			}
			stopChild(ctx, child)
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("managed TCP listener unavailable, retrying", "delay", delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		delay = min(delay*2, 15*time.Second)
	}
}

func (s *supervisor) start(ctx context.Context) (*managedChild, error) {
	// Start idle even when the previous generation served a verified listener.
	// The policy writer must read fresh SQL before enabling it.
	started := time.Now()
	runtime, err := s.adapter.Start(ctx, nil)
	if err != nil {
		return nil, err
	}
	users, ok := runtime.(node.ManagedRuntime)
	source, collectable := runtime.(traffic.Source)
	if !ok || !collectable {
		stopChild(ctx, runtime)
		return nil, node.ErrUnavailable
	}
	if _, err = waitReady(ctx, runtime); err != nil {
		stopChild(ctx, runtime)
		return nil, err
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		stopChild(ctx, runtime)
		return nil, err
	}
	return &managedChild{Runtime: runtime, users: users, source: source, generation: hex.EncodeToString(nonce[:]), started: started}, nil
}

func stopChild(ctx context.Context, child node.Runtime) {
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := child.Stop(stop); err != nil {
		slog.Error("TCP listener shutdown failed")
		select {
		case <-child.Done():
		case <-ctx.Done():
		}
	}
}

func (s *supervisor) current() *managedChild {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.child != nil {
		select {
		case <-s.child.Done():
			return nil
		default:
		}
	}
	return s.child
}

func (s *supervisor) Current() (node.ManagedRuntime, string) {
	if child := s.current(); child != nil {
		return child.users, child.generation
	}
	return nil, ""
}

func (s *supervisor) ReservedPorts() []int {
	if a, ok := s.adapter.(interface{ ReservedPorts() []int }); ok {
		return a.ReservedPorts()
	}
	if child := s.current(); child != nil {
		return child.users.ReservedPorts()
	}
	return nil
}

func (s *supervisor) Ready(ctx context.Context) (string, error) {
	child := s.current()
	if child == nil {
		return "", node.ErrUnavailable
	}
	version, err := child.Ready(ctx)
	if s.current() != child {
		return "", node.ErrUnavailable
	}
	return version, err
}

func (s *supervisor) Traffic(ctx context.Context) ([]traffic.Connection, error) {
	child := s.current()
	if child == nil {
		return nil, node.ErrUnavailable
	}
	connections, err := child.source.Traffic(ctx)
	if s.current() != child {
		return nil, node.ErrUnavailable
	}
	return connections, err
}

func (s *supervisor) TrafficGeneration() string {
	_, generation := s.Current()
	return generation
}

func (s *supervisor) Started() time.Time {
	if child := s.current(); child != nil {
		return child.started
	}
	return time.Time{}
}

func (s *supervisor) Done() <-chan struct{} { return s.done }
func (s *supervisor) Stop(ctx context.Context) error {
	s.cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return errors.New("managed TCP listener shutdown timed out")
	}
}

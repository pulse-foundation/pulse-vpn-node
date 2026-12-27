package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

type fakeManagedChild struct {
	testRuntime
	node.ManagedRuntime
}

func (c *fakeManagedChild) Traffic(context.Context) ([]traffic.Connection, error) { return nil, nil }

type unstableCore struct {
	attempts int
	children []*fakeManagedChild
}

func (c *unstableCore) Start(_ context.Context, v *node.VLESS) (node.Runtime, error) {
	if v != nil {
		return nil, errors.New("stale activation")
	}
	c.attempts++
	if c.attempts == 2 || c.attempts == 3 {
		return nil, errors.New("startup failure")
	}
	child := &fakeManagedChild{testRuntime: testRuntime{done: make(chan struct{}), ready: func(context.Context) (string, error) { return "test", nil }}}
	c.children = append(c.children, child)
	return child, nil
}

func TestManagedSupervisorRecoversFromRepeatedStartupFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		adapter := &unstableCore{}
		s := supervise(t.Context(), adapter)
		defer func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := s.Stop(ctx); err != nil {
				t.Fatal("supervisor failed to stop")
			}
		}()
		synctest.Wait()
		initial := s.TrafficGeneration()
		if initial == "" || len(adapter.children) != 1 {
			t.Fatal("missing initial generation")
		}
		close(adapter.children[0].done)
		synctest.Wait()
		if s.TrafficGeneration() != "" || !s.Started().IsZero() {
			t.Fatal("dead generation still published")
		}
		if _, err := s.Ready(t.Context()); err == nil {
			t.Fatal("dead child ready")
		}
		time.Sleep(7 * time.Second)
		synctest.Wait()
		if adapter.attempts != 4 || !adapter.children[0].stopped || s.TrafficGeneration() == "" || s.TrafficGeneration() == initial {
			t.Fatal("startup retries failed or reused generation")
		}
		if s.Started().IsZero() || !s.Started().Equal(time.Now()) {
			t.Fatal("replacement uptime inherited")
		}
	})
}

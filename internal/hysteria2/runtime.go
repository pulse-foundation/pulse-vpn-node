// Package hysteria2 supervises the official Hysteria 2 binary, HTTP auth and
// traffic statistics. The node reconciler is the sole process writer.
package hysteria2

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

type store interface {
	accessStore
	traffic.Hysteria2Store
}

type Runtime struct {
	binary, directory string
	store             store
	reserved          []int
	child             *process
	failures          int
	mu                sync.RWMutex
	ready             *process
	revision          int64
	online            traffic.Hysteria2Online
}

func New(binary, directory string, store store, reserved []int) *Runtime {
	return &Runtime{binary: binary, directory: directory, store: store, reserved: slices.Clone(reserved)}
}

// Pick distinct loopback ports from the deployment layout, including the
// desired VLESS port even when its process has not yet bound the socket.
func (r *Runtime) addresses(vlessPort int) (string, string) {
	var auth string
	for port := 19091; port <= 19094; port++ {
		if port == vlessPort || slices.Contains(r.reserved, port) {
			continue
		}
		address := "127.0.0.1:" + strconv.Itoa(port)
		if auth != "" {
			return auth, address
		}
		auth = address
	}
	return "", ""
}

func (r *Runtime) Ready() (int64, string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.revision != 0 && r.ready != nil && r.ready.alive() {
		return r.revision, Version
	}
	return 0, ""
}

func (r *Runtime) Online() traffic.Hysteria2Online {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.online.Disabled {
		return r.online
	}
	if r.revision == 0 || r.ready == nil || !r.ready.alive() {
		return traffic.Hysteria2Online{}
	}
	return r.online
}

func (r *Runtime) publish(online traffic.Hysteria2Online) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.online = online
}

func (r *Runtime) Stop(ctx context.Context) {
	r.mu.Lock()
	r.ready = nil
	r.revision = 0
	r.mu.Unlock()
	if r.child != nil {
		r.child.stop(ctx)
		r.child = nil
	}
	r.publish(traffic.Hysteria2Online{})
	r.failures = 0
}

func (r *Runtime) Reconcile(ctx context.Context, snapshot node.UserSnapshot) error {
	settings := snapshot.Hysteria2
	if settings == nil || !settings.Enabled || snapshot.Recovery != nil && snapshot.Recovery.Pending {
		if r.child != nil {
			r.Stop(ctx)
		}
		r.publish(traffic.Hysteria2Online{Disabled: settings != nil && !settings.Enabled})
		return nil
	}
	if r.child != nil && (!r.child.alive() || r.child.settings != *settings) {
		r.Stop(ctx)
	}
	if r.child == nil {
		r.publish(traffic.Hysteria2Online{})
		if snapshot.Revision == 0 {
			return errProcess
		}
		if snapshot.Connection == nil {
			return errProcess
		}
		child, err := r.start(ctx, *settings, snapshot.Connection.Port)
		if err != nil {
			return err
		}
		r.child = child
	}
	p := r.child
	ids := p.registry.update(snapshot)
	err := p.stats.kick(ctx, ids)
	if err == nil && time.Until(p.expiry) < 30*24*time.Hour {
		err = p.renew(time.Now())
	}
	if err == nil {
		err = p.check(ctx)
	}
	if err != nil {
		p.registry.applied(0, nil)
		r.mu.Lock()
		r.ready = nil
		r.mu.Unlock()
		r.failures++
		if r.failures >= 3 {
			slog.Error("Hysteria 2 stopped after repeated control failures")
			r.Stop(ctx)
		}
		return err
	}
	r.failures = 0
	p.registry.applied(snapshot.Revision, ids)
	r.mu.Lock()
	r.ready = p
	r.revision = snapshot.Revision
	r.mu.Unlock()
	return nil
}

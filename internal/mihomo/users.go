package mihomo

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func copyVLESS(v *node.VLESS) *node.VLESS {
	if v == nil {
		return nil
	}
	copy := *v
	copy.Users = append([]node.User(nil), v.Users...)
	copy.Reality.ShortIDs = append([]string(nil), v.Reality.ShortIDs...)
	copy.Reality.ServerNames = append([]string(nil), v.Reality.ServerNames...)
	if x := v.XHTTP; x != nil {
		clone := *x
		clone.Reality.ShortIDs = slices.Clone(x.Reality.ShortIDs)
		clone.Reality.ServerNames = slices.Clone(x.Reality.ServerNames)
		copy.XHTTP = &clone
	}
	return &copy
}

// operation bounds work and serializes mutation/cleanup without holding a state
// mutex across I/O. Stop and child exit cancel the active operation and waiters.
func (p *Process) operation(ctx context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	stop := context.AfterFunc(p.lifetime, cancel)
	release := func() { stop(); cancel() }
	select {
	case <-ctx.Done():
		release()
		return nil, nil, errors.New("core operation cancelled")
	case <-p.operations:
	}
	if ctx.Err() != nil || p.lifetime.Err() != nil {
		p.operations <- struct{}{}
		release()
		return nil, nil, errors.New("core operation cancelled")
	}
	return ctx, func() { p.operations <- struct{}{}; release() }, nil
}

// ApplyUsers validates an immutable desired snapshot with the startup binary,
// reloads the existing child, and retains the artifact only after readiness.
// Failed or ambiguous reloads must be retried with current desired state: restoring
// the previous artifact could re-enable revoked credentials.
func (p *Process) ApplyUsers(ctx context.Context, users []node.User) error {
	p.stateMu.RLock()
	candidate := copyVLESS(p.startupVLESS)
	p.stateMu.RUnlock()
	if candidate == nil {
		return errors.New("live users require a configured VLESS listener")
	}
	candidate.Users = append([]node.User(nil), users...)
	return p.ApplyState(ctx, candidate)
}

// ReservedPorts reports the controller port owned by this runtime. Keep this
// detail in the adapter rather than duplicating it in API or persistence policy.
func (p *Process) ReservedPorts() []int {
	_, port, _ := net.SplitHostPort(p.controllerAddress)
	n, _ := strconv.Atoi(port)
	return []int{n}
}

// VerifiedConnection reports local topology even when the complete desired
// revision failed and recovery restored only RAW.
func (p *Process) VerifiedConnection() *node.VLESS {
	p.stateMu.RLock()
	defer p.stateMu.RUnlock()
	if p.uncertain {
		return nil
	}
	v := copyVLESS(p.startupVLESS)
	if v != nil {
		v.Users = nil
	}
	return v
}

// ApplyState is the single mutation path for both the listener and all users.
// Candidate verification uses candidate settings, never the previous listener.
func (p *Process) ApplyState(ctx context.Context, candidate *node.VLESS) error {
	ctx, release, err := p.operation(ctx)
	if err != nil {
		return err
	}
	defer release()
	candidate = copyVLESS(candidate)
	p.stateMu.RLock()
	previous := copyVLESS(p.startupVLESS)
	uncertain := p.uncertain
	p.stateMu.RUnlock()
	if candidate != nil && candidate.Validate() != nil {
		return errors.New("invalid live configuration")
	}
	owned, err := p.listenerOwnership(ctx, previous, uncertain)
	if err != nil {
		return err
	}
	err = p.reload(ctx, candidate, previous, owned)
	if err == nil || candidate == nil || candidate.XHTTP == nil {
		return err
	}
	// A failed topology change must never restore obsolete credentials.
	p.stateMu.RLock()
	uncertain = p.uncertain
	p.stateMu.RUnlock()
	if !uncertain && previous != nil && slices.Equal(previous.Users, candidate.Users) && candidate.XHTTP.Enabled {
		return err
	}
	owned, recoveryErr := p.listenerOwnership(ctx, previous, uncertain)
	if recoveryErr != nil {
		return errors.New("core reload and recovery failed")
	}
	fallback := copyVLESS(previous)
	if fallback == nil {
		fallback = copyVLESS(candidate)
		fallback.XHTTP = nil
	}
	// A previously working XHTTP socket can be lost during a user reload.
	// Keep its disabled descriptor so pooled parents are denied and swept.
	lostXHTTP := uncertain && fallback.XHTTP != nil && fallback.XHTTP.Enabled &&
		owned[fallback.Port] && !owned[fallback.XHTTP.ListenPort]
	if fallback.XHTTP == nil || !candidate.XHTTP.Enabled || lostXHTTP {
		disabled := *candidate.XHTTP
		disabled.Enabled = false
		fallback.XHTTP = &disabled
	}
	fallback.Users = candidate.Users
	if p.reload(ctx, fallback, previous, owned) != nil {
		return errors.New("core reload and recovery failed")
	}
	return err
}

func (p *Process) activationName(candidate, previous *node.VLESS) string {
	if candidate == nil || candidate.XHTTP == nil || !candidate.XHTTP.Enabled {
		return ""
	}
	if p.xhttpName != "" && previous != nil && previous.XHTTP != nil && previous.XHTTP.Enabled && previous.XHTTP.ListenPort == candidate.XHTTP.ListenPort && previous.XHTTP.Transport == candidate.XHTTP.Transport {
		return p.xhttpName
	}
	p.xhttpEpoch++
	return xhttpPrefix + strconv.FormatUint(p.xhttpEpoch, 10)
}

// After an ambiguous reload only the child's current sockets can establish
// ownership. Use that same observation for recovery selection and preflight.
func (p *Process) listenerOwnership(ctx context.Context, previous *node.VLESS, uncertain bool) (map[int]bool, error) {
	if uncertain {
		return ownedListeners(ctx, p.cmd.Process.Pid)
	}
	owned := map[int]bool{}
	for _, l := range activeListeners(previous) {
		owned[l.Port] = true
	}
	return owned, nil
}

func (p *Process) reload(ctx context.Context, candidate, previous *node.VLESS, owned map[int]bool) error {
	if err := preflight(candidate, p.ReservedPorts()[0], owned); err != nil {
		return err
	}
	xhttpName := p.activationName(candidate, previous)
	data, err := render(p.controllerAddress, p.controller.secret, candidate, xhttpName)
	if err != nil {
		return errors.New("invalid live user configuration")
	}
	dir := filepath.Dir(p.configPath)
	path := filepath.Join(dir, "candidate.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return errors.New("cannot write private candidate configuration")
	}
	defer os.Remove(path)
	validationCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	validation := exec.CommandContext(validationCtx, p.binary, "-t", "-d", dir, "-f", path)
	validation.Stdout = io.Discard
	validation.Stderr = io.Discard
	validation.WaitDelay = time.Second
	if err := validation.Run(); err != nil {
		return errors.New("core candidate validation failed")
	}
	// Check the running core version before applying, as well as after reload.
	if _, err := p.Version(ctx); err != nil {
		return err
	}
	p.stateMu.Lock()
	p.uncertain = true
	for _, l := range activeListeners(previous) {
		p.touched[l.Port] = true
	}
	for _, l := range activeListeners(candidate) {
		p.touched[l.Port] = true
	}
	p.stateMu.Unlock()
	if err := p.controller.Apply(ctx, data); err != nil {
		return err
	}
	if _, err := p.readySettings(ctx, candidate); err != nil {
		return errors.New("core reload postconditions failed")
	}
	for _, l := range activeListeners(candidate) {
		delete(p.touched, l.Port)
	}
	if len(p.touched) > 0 {
		ports, err := ownedListeners(ctx, p.cmd.Process.Pid)
		if err != nil {
			return err
		}
		for port := range p.touched {
			if ports[port] {
				return errors.New("withdrawn VLESS listener still open")
			}
		}
	}
	if candidate != nil && candidate.XHTTP != nil && !candidate.XHTTP.Enabled {
		if _, err := p.controller.sweep(ctx, nil, true, ""); err != nil {
			return err
		}
	}
	if ctx.Err() != nil || p.lifetime.Err() != nil {
		return errors.New("core operation cancelled")
	}
	if err := os.Rename(path, p.configPath); err != nil {
		return errors.New("cannot retain verified core configuration")
	}
	p.stateMu.Lock()
	p.startupVLESS = copyVLESS(candidate)
	p.xhttpName = xhttpName
	p.uncertain = false
	clear(p.touched)
	p.stateMu.Unlock()
	return nil
}

// SweepRevoked performs one bounded sample and selective close pass. The owner
// must repeat it for sessions accepted before removal but observed afterward.
func (p *Process) SweepRevoked(ctx context.Context, names []string) (int, error) {
	ctx, release, err := p.operation(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	v := p.startupVLESS
	return p.controller.sweep(ctx, names, v != nil && v.XHTTP != nil, p.xhttpName)
}

var _ node.UserRuntime = (*Process)(nil)

var _ node.ManagedRuntime = (*Process)(nil)

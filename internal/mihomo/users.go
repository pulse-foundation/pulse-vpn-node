package mihomo

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/listener"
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

// VerifiedConnection returns only known serving settings after a failed apply.
func (p *Process) VerifiedConnection() *node.VLESS {
	p.stateMu.RLock()
	defer p.stateMu.RUnlock()
	if p.uncertain || p.lifetime.Err() != nil {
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
	p.stateMu.RUnlock()
	if candidate != nil && candidate.Validate() != nil {
		return errors.New("invalid live configuration")
	}
	if previous != nil && (candidate == nil || previous.Port != candidate.Port || previous.Listen != candidate.Listen) {
		return errors.New("cannot change the VLESS listen address")
	}
	return p.reload(ctx, candidate, previous)
}

func (p *Process) activationName(candidate, previous *node.VLESS) string {
	if candidate == nil {
		return ""
	}
	if !p.activationUncertain && previous != nil && previous.EffectiveTransport() == candidate.EffectiveTransport() {
		return p.listenerName
	}
	p.epoch++
	return listenerPrefix + strconv.FormatUint(p.epoch, 10)
}

func (p *Process) reload(ctx context.Context, candidate, previous *node.VLESS) error {
	var before string
	if candidate != nil {
		var err error
		before, err = listener.TCP(ctx, p.cmd.Process.Pid, candidate.Port)
		if err != nil {
			return err
		}
	}
	if before == "" && (previous != nil || p.activationUncertain) {
		p.retiredThrough = p.epoch
		// The last verified listener is gone. Even a failed preflight must not
		// publish it again as active.
		p.stateMu.Lock()
		p.uncertain = true
		p.stateMu.Unlock()
		p.activationUncertain = true
	}
	if err := preflight(candidate, p.ReservedPorts()[0], before != ""); err != nil {
		return err
	}
	priorEpoch := p.epoch
	name := p.activationName(candidate, previous)
	data, err := render(p.controllerAddress, p.controller.secret, candidate, name)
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
	p.stateMu.Unlock()
	// Mihomo binds new inbound names before removing retired ones. A
	// same-port replacement must withdraw the old listener first, after
	// candidate validation. Keep both calls inside the same writer operation.
	p.activationUncertain = name != p.listenerName
	if before != "" && p.activationUncertain {
		if err := p.withdrawListener(ctx, candidate.Port); err != nil {
			return err
		}
		p.retiredThrough = priorEpoch
	}
	if err := p.controller.Apply(ctx, data); err != nil {
		return err
	}
	if _, err := p.readySettings(ctx, candidate); err != nil {
		return errors.New("core reload postconditions failed")
	}
	if ctx.Err() != nil || p.lifetime.Err() != nil {
		return errors.New("core operation cancelled")
	}
	if err := os.Rename(path, p.configPath); err != nil {
		return errors.New("cannot retain verified core configuration")
	}
	p.stateMu.Lock()
	p.startupVLESS = copyVLESS(candidate)
	p.listenerName = name
	p.activationUncertain = false
	p.uncertain = false
	p.stateMu.Unlock()
	return nil
}

func (p *Process) withdrawListener(ctx context.Context, port int) error {
	idle, err := render(p.controllerAddress, p.controller.secret, nil, "")
	if err != nil {
		return errors.New("cannot render idle configuration")
	}
	if err = p.controller.Apply(ctx, idle); err != nil {
		return err
	}
	inode, err := listener.TCP(ctx, p.cmd.Process.Pid, port)
	if err != nil || inode != "" {
		return errors.New("VLESS listener withdrawal unverified")
	}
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
	return p.controller.sweep(ctx, names, p.retiredThrough)
}

var _ node.UserRuntime = (*Process)(nil)

var _ node.ManagedRuntime = (*Process)(nil)

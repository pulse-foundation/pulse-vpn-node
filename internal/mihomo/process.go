package mihomo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

type Options struct {
	Binary, Directory, ControllerAddress string
	TCP                                  *node.TCP
}

type Process struct {
	cmd               *exec.Cmd
	done              chan struct{}
	err               error // Written before done closes; read only after observing done.
	configPath        string
	controller        *Controller
	binary            string
	controllerAddress string
	stateMu           sync.RWMutex
	uncertain         bool // The full configuration, including users, needs verification.
	startupTCP        *node.TCP
	leaf              tlsLeaf
	// The operation gate owns these fields. A new activation never reuses a
	// listener name while an old HTTP/2 parent can still submit streams.
	activationUncertain bool // A replacement may have changed the serving listener.
	listenerName        string
	epoch               uint64
	// A confirmed withdrawal retires all earlier listener names, even if
	// the next bind fails. Keep this boundary for late-visible trackers.
	retiredThrough uint64
	operations     chan struct{} // A single writer, with context-aware acquisition.
	lifetime       context.Context
	cancel         context.CancelFunc
}

// Start uses ctx only for startup validation. The caller owns Stop for the child lifetime.
func Start(ctx context.Context, o Options) (*Process, error) {
	o.TCP = copyTCP(o.TCP)
	host, port, err := net.SplitHostPort(o.ControllerAddress)
	n, portErr := strconv.Atoi(port)
	ip := net.ParseIP(host)
	if err != nil || portErr != nil || ip == nil || !ip.IsLoopback() || n < 1 || n > 65535 {
		return nil, errors.New("core controller must bind a loopback IP and valid port")
	}
	if o.TCP != nil {
		if err := o.TCP.Validate(); err != nil {
			return nil, err
		}
		if err := preflight(o.TCP, n, false); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(o.Directory, 0700); err != nil {
		return nil, errors.New("cannot create runtime directory")
	}
	dir, err := os.MkdirTemp(o.Directory, "mihomo-")
	if err != nil {
		return nil, errors.New("cannot create private core directory")
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(dir)
		}
	}()
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, errors.New("cannot create controller secret")
	}
	secret := hex.EncodeToString(entropy[:])
	var name string
	if o.TCP != nil {
		name = listenerPrefix + "1"
	}
	leaf, err := issueLeaf(o.TCP, time.Now())
	if err != nil {
		return nil, err
	}
	data, err := render(o.ControllerAddress, secret, o.TCP, name, leaf)
	if err != nil {
		return nil, errors.New("cannot render core configuration")
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return nil, errors.New("cannot write private core configuration")
	}
	validationCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	validation := exec.CommandContext(validationCtx, o.Binary, "-t", "-d", dir, "-f", path)
	validation.Stdout = io.Discard
	validation.Stderr = io.Discard
	validation.WaitDelay = time.Second
	if err := validation.Run(); err != nil {
		return nil, errors.New("core configuration validation failed")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cmd := exec.Command(o.Binary, "-d", dir, "-f", path)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, errors.New("cannot start core process")
	}
	// Startup/request cancellation never owns the serving child lifetime.
	lifetime, lifetimeCancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &Process{
		cmd: cmd, done: make(chan struct{}), configPath: path,
		controller: NewController("http://"+o.ControllerAddress, secret),
		binary:     o.Binary, controllerAddress: o.ControllerAddress,
		startupTCP: o.TCP, leaf: leaf, listenerName: name, epoch: 1, operations: make(chan struct{}, 1),
		lifetime: lifetime, cancel: lifetimeCancel,
	}
	p.operations <- struct{}{}
	started = true
	go func() {
		if err := cmd.Wait(); err != nil {
			p.err = errors.New("core process exited unsuccessfully")
		}
		p.cancel()
		// Let cancelled operations release files before removing the runtime directory.
		<-p.operations
		_ = os.RemoveAll(dir)
		close(p.done)
		p.operations <- struct{}{}
	}()
	return p, nil
}

func (p *Process) Done() <-chan struct{} { return p.done }
func (p *Process) Err() error            { <-p.done; return p.err }

func (p *Process) Version(ctx context.Context) (string, error) {
	if p.lifetime.Err() != nil {
		return "", errors.New("core process is stopped")
	}
	select {
	case <-p.done:
		return "", errors.New("core process is stopped")
	default:
	}
	return p.controller.Version(ctx)
}

// Ready verifies controller, listener ownership and TCP reachability, not end-to-end VPN health.
func (p *Process) Ready(ctx context.Context) (string, error) {
	p.stateMu.RLock()
	settings := copyTCP(p.startupTCP)
	leaf := p.leaf
	uncertain := p.uncertain
	p.stateMu.RUnlock()
	if uncertain {
		return "", errors.New("core configuration is not verified")
	}
	return p.readySettings(ctx, settings, leaf)
}
func (p *Process) readySettings(ctx context.Context, settings *node.TCP, leaf tlsLeaf) (string, error) {
	version, err := p.Version(ctx)
	if err != nil {
		return "", err
	}
	if settings != nil {
		if err := ownsListener(ctx, p.cmd.Process.Pid, settings.Port); err != nil {
			return "", err
		}
		d := net.Dialer{Timeout: time.Second}
		if settings.AnyTLS != nil {
			if err := verifyAnyTLS(ctx, settings, leaf); err != nil {
				return "", err
			}
			return version, nil
		}
		conn, err := d.DialContext(ctx, "tcp", settings.ProbeAddress())
		if err != nil {
			return "", errors.New("TCP listener unavailable")
		}
		_ = conn.Close()
	}
	return version, nil
}

func (p *Process) Stop(ctx context.Context) error {
	p.cancel()
	select {
	case <-p.done:
		return nil
	default:
	}
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return errors.New("cannot signal core process")
	}
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return errors.New("cannot kill core process")
		}
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-p.done:
			return nil
		case <-timer.C:
			return errors.New("core process did not exit after kill")
		}
	}
}

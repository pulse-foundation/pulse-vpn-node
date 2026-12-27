package hysteria2

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/listener"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

const Version = "v2.14.1"
const udpPort = 8443

var errProcess = errors.New("Hysteria 2 unavailable")

type process struct {
	settings  node.Hysteria2Settings
	dir       string
	expiry    time.Time
	cmd       *exec.Cmd
	done      chan struct{}
	auth      *http.Server
	authDone  chan struct{}
	registry  *registry
	stats     stats
	collector *collector
	cancel    context.CancelFunc
	collected chan struct{}
}

func (p *process) renew(now time.Time) error {
	bundle, expiry, err := p.settings.IssueLeaf(now)
	if err != nil || expiry.Before(now.Add(30*24*time.Hour)) {
		return errProcess
	}
	temp := filepath.Join(p.dir, "next.pem")
	if os.WriteFile(temp, bundle, 0600) != nil || os.Rename(temp, filepath.Join(p.dir, "tls.pem")) != nil {
		return errProcess
	}
	p.expiry = expiry
	return nil
}

func (p *process) configuration(authAddress string) ([]byte, error) {
	path := filepath.Join(p.dir, "tls.pem")
	return json.Marshal(map[string]any{
		"listen":       ":" + strconv.Itoa(udpPort),
		"tls":          map[string]string{"cert": path, "key": path},
		"auth":         map[string]any{"type": "http", "http": map[string]string{"url": "http://" + authAddress + "/auth"}},
		"trafficStats": map[string]string{"listen": p.stats.address, "secret": p.stats.secret},
	})
}

func (r *Runtime) start(ctx context.Context, settings node.Hysteria2Settings, vlessPort int) (*process, error) {
	authAddress, statsAddress := r.addresses(vlessPort)
	if statsAddress == "" {
		return nil, errProcess
	}
	if os.MkdirAll(r.directory, 0700) != nil {
		return nil, errProcess
	}
	dir, err := os.MkdirTemp(r.directory, "hysteria2-")
	if err != nil {
		return nil, errProcess
	}
	p := &process{settings: settings, dir: dir, done: make(chan struct{}), authDone: make(chan struct{}),
		registry: &registry{store: r.store, sessions: map[string]*session{}},
	}
	started := false
	defer func() {
		if !started {
			p.stop(ctx)
		}
	}()
	versionCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	version, err := exec.CommandContext(versionCtx, r.binary, "version").Output()
	if err != nil || !strings.Contains(string(version), "Version:\t"+Version+"\n") {
		return nil, errProcess
	}
	if p.renew(time.Now()) != nil {
		return nil, errProcess
	}
	var nonce [32]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return nil, errProcess
	}
	p.stats = stats{secret: hex.EncodeToString(nonce[:]), address: statsAddress, client: &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	config, err := p.configuration(authAddress)
	if err != nil || os.WriteFile(filepath.Join(dir, "server.json"), config, 0600) != nil {
		return nil, errProcess
	}
	ln, err := net.Listen("tcp", authAddress)
	if err != nil {
		return nil, errProcess
	}
	p.auth = &http.Server{Handler: p.registry, ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096}
	go func() { defer close(p.authDone); _ = p.auth.Serve(ln) }()
	cmd := exec.Command(r.binary, "server", "-c", filepath.Join(dir, "server.json"))
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if cmd.Start() != nil {
		return nil, errProcess
	}
	p.cmd = cmd
	go func() { defer close(p.done); _ = cmd.Wait() }()
	timeout, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for p.check(timeout) != nil {
		select {
		case <-timeout.Done():
			return nil, errProcess
		case <-p.done:
			return nil, errProcess
		case <-p.authDone:
			return nil, errProcess
		case <-time.After(50 * time.Millisecond):
		}
	}
	var generation [16]byte
	if _, err = rand.Read(generation[:]); err != nil {
		return nil, errProcess
	}
	p.collector = &collector{stats: p.stats, registry: p.registry, store: r.store, generation: hex.EncodeToString(generation[:]), publish: r.publish}
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	p.cancel = stop
	p.collected = make(chan struct{})
	go func() { defer close(p.collected); p.collector.run(life) }()
	started = true
	return p, nil
}

func (p *process) alive() bool {
	select {
	case <-p.done:
		return false
	case <-p.authDone:
		return false
	default:
		return true
	}
}

func (p *process) check(ctx context.Context) error {
	if !p.alive() {
		return errProcess
	}
	inode, err := listener.UDP(ctx, p.cmd.Process.Pid, udpPort)
	if err != nil || inode == "" {
		return errProcess
	}
	_, err = p.stats.online(ctx)
	return err
}

func (p *process) stop(ctx context.Context) {
	if p.auth != nil {
		p.registry.applied(0, nil)
		authCtx, cancel := context.WithTimeout(ctx, time.Second)
		if p.auth.Shutdown(authCtx) != nil {
			_ = p.auth.Close()
		}
		cancel()
		<-p.authDone
	}
	if p.cancel != nil {
		p.cancel()
		<-p.collected
		final, cancel := context.WithTimeout(ctx, time.Second)
		select {
		case <-p.done:
		default:
			if p.collector.finish(final) != nil {
				slog.Warn("Hysteria 2 final traffic sample unavailable")
			}
		}
		cancel()
	}
	if p.cmd != nil {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-ctx.Done():
			_ = p.cmd.Process.Kill()
			<-p.done
		case <-time.After(time.Second):
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	}
	_ = os.RemoveAll(p.dir)
}

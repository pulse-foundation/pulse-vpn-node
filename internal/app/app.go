package app

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/config"
	"github.com/pulse-foundation/pulse-vpn-node/internal/httpapi"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/telemetry"
	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

func run(ctx context.Context, cfg config.Config, adapter node.Core) error {
	return runManaged(ctx, cfg, adapter, nil)
}

func runManaged(ctx context.Context, cfg config.Config, adapter node.Core, store node.UserStore) error {
	return runWithHysteria2(ctx, cfg, adapter, store, nil)
}

type optionalRuntime interface {
	node.Hysteria2Runtime
	Online() traffic.Hysteria2Online
}

func runWithHysteria2(ctx context.Context, cfg config.Config, adapter node.Core, store node.UserStore, newHY func([]int) optionalRuntime) error {
	agentStart := time.Now()
	// Direct embedding callers may omit telemetry configuration; environment-based
	// startup has already loaded and validated the explicit settings file.
	if cfg.Telemetry.SampleIntervalSeconds == 0 {
		cfg.Telemetry = config.DefaultTelemetry()
	}
	if err := cfg.Telemetry.Validate(); err != nil {
		return err
	}
	cfg.Telemetry.Probes.Timeout = time.Duration(cfg.Telemetry.ProbeTimeoutMilliseconds) * time.Millisecond
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return errors.New("cannot bind management listener")
	}
	defer listener.Close()
	var core node.Runtime
	var managed *supervisor
	var version string
	coreStart := time.Now()
	if _, ok := store.(node.ManagedStore); ok {
		cfg.VLESS = nil
		managed = supervise(ctx, adapter)
		core = managed
	} else {
		core, err = adapter.Start(ctx, cfg.VLESS.TCP())
		if err != nil {
			return err
		}
	}
	var joinTelemetry func()
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := core.Stop(stopCtx); err != nil {
			slog.Error("core shutdown failed", "error", err)
		}
		// Reap the serving child before joining OS observation workers: a broken
		// kernel/filesystem must not make telemetry keep a VPN process alive.
		if joinTelemetry != nil {
			joinTelemetry()
		}
	}()
	if managed == nil {
		version, err = waitReady(ctx, core)
		if err != nil {
			return err
		}
	}
	var manager *node.UserManager
	var collector *traffic.Collector
	var hy optionalRuntime
	if store != nil {
		ports := []int{listener.Addr().(*net.TCPAddr).Port}
		if managed != nil {
			if newHY != nil {
				hy = newHY(append(ports, managed.ReservedPorts()...))
			}
			manager = node.NewManagedUserManager(store, managed, ports...)
		} else {
			users, ok := core.(node.UserRuntime)
			if !ok {
				return errors.New("selected core does not support live users")
			}
			manager = node.NewUserManager(store, users, ports...)
		}
		if hy != nil {
			manager.WithHysteria2(hy)
		}
		workerCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); manager.Run(workerCtx) }()
		defer func() { cancel(); <-done }()
		if trafficStore, ok := store.(traffic.Store); ok {
			source, ok := core.(traffic.Source)
			if !ok {
				return errors.New("selected core does not support traffic observations")
			}
			collector, err = traffic.NewCollector(source, trafficStore)
			if err != nil {
				return err
			}
			if hy != nil {
				collector.WithHysteria2(hy.Online)
			}
			trafficCtx, cancelTraffic := context.WithCancel(ctx)
			trafficDone := make(chan struct{})
			go func() { defer close(trafficDone); collector.Run(trafficCtx) }()
			defer func() { cancelTraffic(); <-trafficDone }()
		}
	}
	buffer, stopTelemetry, err := startTelemetry(ctx, cfg.Telemetry, core, manager, store, agentStart, coreStart)
	if err != nil {
		return err
	}
	joinTelemetry = stopTelemetry
	services := httpapi.Services{StartupVLESS: cfg.VLESS, Users: manager, Telemetry: buffer, SampleInterval: time.Duration(cfg.Telemetry.SampleIntervalSeconds) * time.Second, ProbeInterval: time.Duration(cfg.Telemetry.ProbeIntervalSeconds) * time.Second}

	var trafficSnapshot func() *traffic.View
	if collector != nil {
		trafficSnapshot = collector.ExportSnapshot
	}
	if cfg.TelemetryExportFile != "" {
		delivery, stopDelivery := startTelemetryDelivery(ctx, cfg.TelemetryExportFile, buffer, telemetry.ExporterOptions{TrafficSnapshot: trafficSnapshot, SampleMaxAge: 3 * time.Duration(cfg.Telemetry.SampleIntervalSeconds) * time.Second, ProbeMaxAge: 3 * time.Duration(cfg.Telemetry.ProbeIntervalSeconds) * time.Second})
		defer stopDelivery()
		services.TelemetryDelivery = delivery
	}
	// Avoid a typed nil interface for the optional traffic endpoint.
	if collector != nil {
		services.Traffic = collector
	}
	handler := httpapi.NewWithServices(cfg.Token, cfg.VLESS != nil, core.Ready, services)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8 * 1024}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	slog.Info("agent ready", "coreVersion", version, "vpnConfigured", cfg.VLESS != nil)
	var result error
	select {
	case <-ctx.Done():
	case <-core.Done():
		result = errors.New("core exited unexpectedly")
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			result = errors.New("management server stopped unexpectedly")
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
	}
	return result
}

func waitReady(ctx context.Context, core node.Runtime) (string, error) {
	readyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if version, err := core.Ready(readyCtx); err == nil {
			return version, nil
		}
		select {
		case <-readyCtx.Done():
			return "", errors.New("core readiness deadline exceeded or startup cancelled")
		case <-core.Done():
			return "", errors.New("core exited before readiness")
		case <-ticker.C:
		}
	}
}

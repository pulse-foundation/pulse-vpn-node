package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/telemetry"
)

type Status struct {
	TelemetryDelivery *telemetry.ExportStatus `json:"telemetryDelivery,omitempty"`
	Capabilities      Capabilities            `json:"capabilities"`
	Status            string                  `json:"status"`
	VPNConfigured     bool                    `json:"vpnConfigured"`
	Core              CoreStatus              `json:"core"`
}

type Capabilities struct {
	RecoveryImportVersion      int      `json:"recoveryImportVersion,omitempty"`
	Hysteria2Version           int      `json:"hysteria2Version,omitempty"`
	Hysteria2Ready             *bool    `json:"hysteria2Ready,omitempty"`
	TCPProtocols               []string `json:"tcpProtocols,omitempty"`
	TCPProtocolVersion         int      `json:"tcpProtocolVersion,omitempty"`
	ConnectionTransports       []string `json:"connectionTransports,omitempty"`
	ConnectionTransportVersion int      `json:"connectionTransportVersion,omitempty"`
	TelemetryPushVersion       int      `json:"telemetryPushVersion"`
	AccessExpiry               bool     `json:"accessExpiry"`
	AccessRecovery             bool     `json:"accessRecovery"`
	ConnectionCreate           bool     `json:"connectionCreate"`
	UserDelete                 bool     `json:"userDelete"`
	UserRotate                 bool     `json:"userRotate"`
}

type CoreStatus struct {
	Version string `json:"version,omitempty"`
}

// New exposes process readiness only. It does not claim VPN connectivity.
func New(token string, vpnConfigured bool, check func(context.Context) (string, error)) http.Handler {
	return NewWithUsers(token, vpnConfigured, check, nil)
}

func NewWithUsers(token string, vpnConfigured bool, check func(context.Context) (string, error), users *node.UserManager) http.Handler {
	return NewWithTraffic(token, vpnConfigured, check, users, nil)
}

func NewWithTraffic(token string, vpnConfigured bool, check func(context.Context) (string, error), users *node.UserManager, traffic trafficReader) http.Handler {
	return NewWithServices(token, vpnConfigured, check, Services{Users: users, Traffic: traffic})
}

type Services struct {
	TelemetryDelivery interface{ Status() telemetry.ExportStatus }
	StartupVLESS      *node.VLESS
	Users             *node.UserManager
	Traffic           trafficReader
	Telemetry         *telemetry.Buffer
	SampleInterval    time.Duration
	ProbeInterval     time.Duration
}

func NewWithServices(token string, vpnConfigured bool, check func(context.Context) (string, error), services Services) http.Handler {
	mux := http.NewServeMux()
	connectionRoutes(mux, services.StartupVLESS, services.Users)
	userRoutes(mux, services.Users)
	hysteria2Routes(mux, services.Users)
	trafficRoutes(mux, services.Traffic)
	telemetryRoutes(mux, services.Telemetry, services.SampleInterval, services.ProbeInterval)
	mux.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		version, err := check(ctx)
		configured := vpnConfigured
		managed := services.Users != nil && services.Users.Managed()
		if managed {
			configured = services.Users.Connection() != nil
		}
		status := Status{Status: "ready", VPNConfigured: configured, Core: CoreStatus{Version: version}}
		code := http.StatusOK
		if err != nil {
			status = Status{Status: "degraded", VPNConfigured: configured}
			code = http.StatusServiceUnavailable
		}
		if managed {
			status.Capabilities = Capabilities{
				ConnectionTransportVersion: node.ConnectionTransportVersion,
				ConnectionTransports:       node.SupportedTransports(),
				AccessRecovery:             services.Users.AccessPolicySupported(),
				AccessExpiry:               services.Users.AccessPolicySupported(),
				ConnectionCreate:           true,
				UserDelete:                 true,
				UserRotate:                 true,
			}
		}

		if managed && services.Users.RecoveryImportSupported() {
			status.Capabilities.RecoveryImportVersion = 1
		}
		if managed && services.Users.TCPSupported() {
			status.Capabilities.TCPProtocolVersion = node.TCPProtocolVersion
			status.Capabilities.TCPProtocols = []string{node.ProtocolVLESS, node.ProtocolAnyTLS}
		}
		if managed && services.Users.Hysteria2Supported() {
			status.Capabilities.Hysteria2Version = 1
			status.Capabilities.Hysteria2Ready = services.Users.Hysteria2Ready()
		}
		if services.TelemetryDelivery != nil {
			status.Capabilities.TelemetryPushVersion = 1
			delivery := services.TelemetryDelivery.Status()
			status.TelemetryDelivery = &delivery
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(status)
	})
	expected := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		auth := r.Header.Get("Authorization")
		provided := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
		if token == "" || len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(auth, "Bearer ") || subtle.ConstantTimeCompare(expected[:], provided[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

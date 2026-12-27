package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func connectionRoutes(mux *http.ServeMux, startup *node.VLESS, manager *node.UserManager) {
	connection, err := node.DescribeConnection(startup)
	mux.HandleFunc("GET /api/v1/connection", func(w http.ResponseWriter, r *http.Request) {
		if err != nil {
			http.Error(w, "connection settings unavailable", http.StatusServiceUnavailable)
			return
		}
		current := connection
		if manager != nil && manager.Managed() {
			current = manager.Connection()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			SchemaVersion int              `json:"schemaVersion"`
			Connection    *node.Connection `json:"connection"`
		}{SchemaVersion: 1, Connection: current})
	})
	mux.HandleFunc("GET /api/v1/connection/endpoints", func(w http.ResponseWriter, r *http.Request) {
		if manager == nil {
			userError(w, node.ErrUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		view, err := manager.Endpoints(ctx)
		if err != nil {
			userError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})
	mux.HandleFunc("PUT /api/v1/connection/endpoints/xhttp", func(w http.ResponseWriter, r *http.Request) {
		if manager == nil || !manager.Managed() {
			userError(w, node.ErrUnavailable)
			return
		}
		var body struct {
			ExpectedRevision int64               `json:"expectedRevision"`
			Enabled          *bool               `json:"enabled"`
			ListenPort       int                 `json:"listenPort"`
			Transport        node.XHTTPTransport `json:"transport"`
		}
		if !decodeConnection(w, r, &body) || body.Enabled == nil || body.ExpectedRevision < 1 {
			userError(w, node.ErrInvalid)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		op, err := manager.ChangeXHTTP(ctx, node.XHTTPChange{Key: r.Header.Get("Idempotency-Key"), ExpectedRevision: body.ExpectedRevision, Enabled: *body.Enabled, ListenPort: body.ListenPort, Transport: body.Transport})
		connectionResult(w, op, err)
	})
	mux.HandleFunc("PUT /api/v1/connection", func(w http.ResponseWriter, r *http.Request) {
		if manager == nil || !manager.Managed() {
			http.Error(w, "managed connection creation unavailable", http.StatusServiceUnavailable)
			return
		}
		var body node.ConnectionChange
		if !decodeConnection(w, r, &body) || body.ExpectedRevision < 1 {
			userError(w, node.ErrInvalid)
			return
		}
		body.Key = r.Header.Get("Idempotency-Key")
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		operation, err := manager.CreateConnection(ctx, body)
		connectionResult(w, operation, err)
	})
}

func decodeConnection(w http.ResponseWriter, r *http.Request, body any) bool {
	if len(r.Header.Values("Idempotency-Key")) != 1 {
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	return decoder.Decode(body) == nil && decoder.Decode(new(any)) == io.EOF
}

func connectionResult(w http.ResponseWriter, operation node.Operation, err error) {
	if err != nil {
		userError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/operations/"+strconv.FormatInt(operation.Revision, 10))
	writeJSON(w, http.StatusAccepted, operation)
}

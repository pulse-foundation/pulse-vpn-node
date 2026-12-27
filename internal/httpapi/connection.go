package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func connectionRoutes(mux *http.ServeMux, startup *node.VLESS, manager *node.UserManager) {
	connection, err := node.DescribeConnection(startup.TCP())
	mux.HandleFunc("GET /api/v1/connection", func(w http.ResponseWriter, r *http.Request) {
		if err != nil {
			http.Error(w, "connection settings unavailable", http.StatusServiceUnavailable)
			return
		}
		view := node.ConnectionView{SchemaVersion: 1, Connection: connection, DesiredConnection: connection}
		if manager != nil && manager.Managed() {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			var err error
			view, err = manager.ConnectionView(ctx)
			if err != nil {
				userError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, view)
	})
	mux.HandleFunc("PUT /api/v1/connection/tcp", func(w http.ResponseWriter, r *http.Request) {
		if manager == nil || !manager.TCPSupported() {
			userError(w, node.ErrUnavailable)
			return
		}
		var body node.TCPChange
		if !decodeTCP(w, r, &body) {
			userError(w, node.ErrInvalid)
			return
		}
		body.Key = r.Header.Get("Idempotency-Key")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		op, err := manager.ChangeTCP(ctx, body)
		connectionResult(w, op, err)
	})
	mux.HandleFunc("PUT /api/v1/connection/transport", func(w http.ResponseWriter, r *http.Request) {
		if manager == nil || !manager.Managed() {
			userError(w, node.ErrUnavailable)
			return
		}
		var body node.TransportChange
		if !decodeConnection(w, r, &body) || body.ExpectedRevision < 1 {
			userError(w, node.ErrInvalid)
			return
		}
		body.Key = r.Header.Get("Idempotency-Key")
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		op, err := manager.ChangeTransport(ctx, body)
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

func decodeTCP(w http.ResponseWriter, r *http.Request, body *node.TCPChange) bool {
	if len(r.Header.Values("Idempotency-Key")) != 1 {
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	var raw json.RawMessage
	if decoder.Decode(&raw) != nil || decoder.Decode(new(any)) != io.EOF {
		return false
	}
	fields := map[string]json.RawMessage{}
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for k, v := range fields {
		switch k {
		case "expectedRevision", "listenPort", "protocol", "reality", "transport", "ip", "credentials":
		default:
			return false
		}
		if string(v) == "null" {
			return false
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(body) != nil || body.Validate() != nil {
		return false
	}
	if body.Protocol == node.ProtocolVLESS && (fields["ip"] != nil || fields["credentials"] != nil) {
		return false
	}
	return true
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

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func hysteria2Routes(mux *http.ServeMux, manager *node.UserManager) {
	if manager == nil || !manager.Hysteria2Supported() {
		return
	}
	mux.HandleFunc("GET /api/v1/hysteria2", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		view, err := manager.Hysteria2View(ctx)
		if err != nil {
			userError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})
	mux.HandleFunc("PUT /api/v1/hysteria2", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ExpectedRevision int64           `json:"expectedRevision"`
			Enabled          *bool           `json:"enabled"`
			IP               json.RawMessage `json:"ip"`
			Credentials      json.RawMessage `json:"credentials"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		decoder.DisallowUnknownFields()
		if len(r.Header.Values("Idempotency-Key")) != 1 || decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || body.Enabled == nil || *body.Enabled != (body.IP != nil) {
			userError(w, node.ErrInvalid)
			return
		}
		change := node.Hysteria2Change{ExpectedRevision: body.ExpectedRevision, Enabled: *body.Enabled, Key: r.Header.Get("Idempotency-Key")}
		if change.Enabled && json.Unmarshal(body.IP, &change.IP) != nil || !change.Enabled && body.Credentials != nil {
			userError(w, node.ErrInvalid)
			return
		}
		if body.Credentials != nil {
			credentials := json.NewDecoder(bytes.NewReader(body.Credentials))
			credentials.DisallowUnknownFields()
			if credentials.Decode(&change.Credentials) != nil || change.Credentials == nil {
				userError(w, node.ErrInvalid)
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		op, err := manager.ChangeHysteria2(ctx, change)
		connectionResult(w, op, err)
	})
}

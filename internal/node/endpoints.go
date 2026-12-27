package node

import (
	"context"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

const EndpointsVersion = 1
const RawID = "raw"
const XHTTPID = "xhttp"

type XHTTPTransport struct {
	Type string `json:"type"`
	Mode string `json:"mode"`
	Path string `json:"path"`
}

type XHTTP struct {
	ID         string         `json:"id"`
	Enabled    bool           `json:"enabled"`
	ListenPort int            `json:"listenPort"`
	Transport  XHTTPTransport `json:"transport"`
	Reality    Reality        `json:"reality"`
}

type XHTTPChange struct {
	Key              string         `json:"-"`
	ExpectedRevision int64          `json:"expectedRevision"`
	Enabled          bool           `json:"enabled"`
	ListenPort       int            `json:"listenPort"`
	Transport        XHTTPTransport `json:"transport"`
}

var pathPattern = regexp.MustCompile(`^/([a-zA-Z0-9_-]+/)+$`)

func (v VLESS) validateXHTTP() error {
	x := v.XHTTP
	if x.ID != XHTTPID || x.ListenPort == v.Port || x.Transport.Type != XHTTPID || x.Transport.Mode != "auto" || len(x.Transport.Path) > 128 || !pathPattern.MatchString(x.Transport.Path) {
		return ErrInvalid
	}
	if x.Reality.Destination != v.Reality.Destination || !slices.Equal(x.Reality.ServerNames, v.Reality.ServerNames) {
		return ErrInvalid
	}
	for _, raw := range v.Reality.ShortIDs {
		for _, id := range x.Reality.ShortIDs {
			if strings.TrimRight(strings.ToLower(raw), "0") == strings.TrimRight(strings.ToLower(id), "0") {
				return ErrInvalid
			}
		}
	}
	other := x.listener(v.Listen)
	if other.Validate() != nil {
		return ErrInvalid
	}
	a, err := v.Reality.publicKey()
	if err != nil {
		return ErrInvalid
	}
	b, err := x.Reality.publicKey()
	if err != nil || a == b {
		return ErrInvalid
	}
	return nil
}

func (x XHTTP) listener(listen string) VLESS {
	return VLESS{Listen: listen, Port: x.ListenPort, Reality: x.Reality}
}

func (c XHTTPChange) Settings(current *VLESS) (*VLESS, error) {
	if current == nil || (!c.Enabled && current.XHTTP == nil) {
		return nil, ErrConflict
	}
	v := *current
	x := XHTTP{ID: XHTTPID, Enabled: c.Enabled, ListenPort: c.ListenPort, Transport: c.Transport}
	if current.XHTTP == nil {
		var err error
		x.Reality, err = newReality(v.Reality.Destination, v.Reality.ServerNames)
		if err != nil {
			return nil, err
		}
	} else {
		x.Reality = current.XHTTP.Reality
	}
	v.XHTTP = &x
	if v.Validate() != nil {
		return nil, ErrInvalid
	}
	if current.XHTTP != nil && (!c.Enabled || current.XHTTP.Enabled) && (c.ListenPort != current.XHTTP.ListenPort || c.Transport != current.XHTTP.Transport) {
		return nil, ErrConflict
	}
	return &v, nil
}

type Endpoint struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
	Connection
}

type EndpointsView struct {
	SchemaVersion     int         `json:"schemaVersion"`
	Revision          int64       `json:"revision"`
	AppliedRevision   int64       `json:"appliedRevision"`
	Endpoints         []Endpoint  `json:"endpoints"`
	VerifiedEndpoints *[]Endpoint `json:"verifiedEndpoints,omitempty"`
}

func (m *UserManager) Endpoints(ctx context.Context) (EndpointsView, error) {
	if !m.Managed() {
		return EndpointsView{}, ErrUnavailable
	}
	// The writer can publish a recovery topology without advancing the applied
	// revision. Require one local publication to span the SQL snapshot.
	for ctx.Err() == nil {
		m.mu.RLock()
		version := m.verifiedVersion
		m.mu.RUnlock()

		snapshot, err := m.store.Snapshot(ctx)
		if cancelled := ctx.Err(); cancelled != nil {
			return EndpointsView{}, cancelled
		}
		if err != nil {
			return EndpointsView{}, err
		}
		m.mu.RLock()
		stable := version == m.verifiedVersion
		applied, verified := m.status.AppliedRevision, m.verified
		m.mu.RUnlock()
		if stable {
			return describeEndpointsView(snapshot, applied, verified)
		}
	}
	return EndpointsView{}, ctx.Err()
}

func describeEndpointsView(snapshot UserSnapshot, applied int64, verified *VLESS) (EndpointsView, error) {
	var err error
	view := EndpointsView{SchemaVersion: EndpointsVersion, Revision: snapshot.Revision, AppliedRevision: applied}
	view.Endpoints, err = describeEndpoints(snapshot.Connection)
	if err != nil {
		return EndpointsView{}, err
	}
	// Emergency expiry can change local service at the same revision. Compare
	// public descriptors so credentials and pointer identity do not affect GET.
	current, err := describeEndpoints(verified)
	if err != nil {
		return EndpointsView{}, err
	}
	if applied != snapshot.Revision || !reflect.DeepEqual(view.Endpoints, current) {
		view.VerifiedEndpoints = &current
	}
	return view, nil
}

func describeEndpoints(v *VLESS) ([]Endpoint, error) {
	endpoints := []Endpoint{}
	if v == nil {
		return endpoints, nil
	}
	raw, err := DescribeConnection(v)
	if err != nil {
		return nil, ErrUnavailable
	}
	endpoints = append(endpoints, Endpoint{ID: RawID, Enabled: true, Connection: *raw})
	if x := v.XHTTP; x != nil {
		listener := x.listener(v.Listen)
		desc, err := DescribeConnection(&listener)
		if err != nil {
			return nil, ErrUnavailable
		}
		desc.Transport = ConnectionTransport{Type: XHTTPID, Mode: x.Transport.Mode, Path: x.Transport.Path}
		endpoints = append(endpoints, Endpoint{ID: XHTTPID, Enabled: x.Enabled, Connection: *desc})
	}
	return endpoints, nil
}

func (m *UserManager) ChangeXHTTP(ctx context.Context, c XHTTPChange) (Operation, error) {
	store, ok := m.store.(ManagedStore)
	if !ok {
		return Operation{}, ErrUnavailable
	}
	return store.ChangeXHTTP(ctx, c, m.validatePort)
}

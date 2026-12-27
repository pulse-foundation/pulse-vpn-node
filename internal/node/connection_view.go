package node

import "context"

type ConnectionView struct {
	SchemaVersion     int         `json:"schemaVersion"`
	Revision          int64       `json:"revision"`
	AppliedRevision   int64       `json:"appliedRevision"`
	Connection        *Connection `json:"connection"`
	DesiredConnection *Connection `json:"desiredConnection"`
}

func (m *UserManager) ConnectionView(ctx context.Context) (ConnectionView, error) {
	if !m.Managed() {
		return ConnectionView{}, ErrUnavailable
	}
	// The writer can publish a verified connection without advancing the applied
	// revision. Require one local publication to span the SQL snapshot.
	for ctx.Err() == nil {
		m.mu.RLock()
		version := m.verifiedVersion
		m.mu.RUnlock()

		snapshot, err := m.store.Snapshot(ctx)
		if cancelled := ctx.Err(); cancelled != nil {
			return ConnectionView{}, cancelled
		}
		if err != nil {
			return ConnectionView{}, err
		}
		m.mu.RLock()
		stable := version == m.verifiedVersion
		applied, verified := m.status.AppliedRevision, m.verified
		if !m.currentGeneration() {
			applied = 0
			verified = nil
		}
		m.mu.RUnlock()
		if stable {
			desired, err := DescribeConnection(snapshot.Connection)
			if err != nil {
				return ConnectionView{}, ErrUnavailable
			}
			current, err := DescribeConnection(verified)
			if err != nil {
				return ConnectionView{}, ErrUnavailable
			}
			return ConnectionView{SchemaVersion: 1, Revision: snapshot.Revision, AppliedRevision: applied, Connection: current, DesiredConnection: desired}, nil
		}
	}
	return ConnectionView{}, ctx.Err()
}

func (m *UserManager) ChangeTransport(ctx context.Context, c TransportChange) (Operation, error) {
	store, ok := m.store.(ManagedStore)
	if !ok {
		return Operation{}, ErrUnavailable
	}
	return store.ChangeTransport(ctx, c, m.validatePort)
}

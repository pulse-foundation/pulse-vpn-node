package postgres

import (
	"context"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"github.com/pulse-foundation/pulse-vpn-node/internal/traffic"
)

// The HY2 child has its own generation. It emits destructive deltas, so its
// collector never reads again until the previous batch is durably acknowledged.
func (s *Store) StartHysteria2Traffic(ctx context.Context, generation string) error {
	if !keyPattern.MatchString(generation) {
		return node.ErrInvalid
	}
	_, err := s.pool.Exec(ctx, `UPDATE node_traffic_state SET hysteria2_generation=$1,hysteria2_sequence=0,hysteria2_observed_at=NULL
 WHERE singleton AND hysteria2_generation<>$1`, generation)
	return sanitized(err)
}

func (s *Store) ApplyHysteria2Traffic(ctx context.Context, b traffic.Hysteria2Batch) error {
	if !keyPattern.MatchString(b.Generation) || b.Sequence < 1 || !validTrafficTime(b.ObservedAt) || len(b.Users) > traffic.MaxConnections {
		return node.ErrInvalid
	}
	names, uploads, downloads := []string{}, []int64{}, []int64{}
	for name, u := range b.Users {
		if !namePattern.MatchString(name) || u.UploadBytes < 0 || u.DownloadBytes < 0 {
			return node.ErrInvalid
		}
		names = append(names, name)
		uploads = append(uploads, u.UploadBytes)
		downloads = append(downloads, u.DownloadBytes)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return node.ErrUnavailable
	}
	defer tx.Rollback(ctx)
	var generation string
	var sequence int64
	if err = tx.QueryRow(ctx, `SELECT hysteria2_generation,hysteria2_sequence FROM node_traffic_state WHERE singleton FOR UPDATE`).Scan(&generation, &sequence); err != nil {
		return node.ErrUnavailable
	}
	if b.Generation != generation || b.Sequence > sequence+1 {
		return node.ErrConflict
	}
	if b.Sequence <= sequence {
		return nil
	}
	if _, err = tx.Exec(ctx, `INSERT INTO node_traffic_totals(user_name,upload_bytes,download_bytes,hysteria2_upload_bytes,hysteria2_download_bytes,last_activity_at)
 SELECT usr,up,down,up,down,CASE WHEN up>0 OR down>0 THEN $4::timestamptz END
 FROM unnest($1::text[],$2::bigint[],$3::bigint[]) AS p(usr,up,down)
 ON CONFLICT(user_name) DO UPDATE SET
 upload_bytes=node_traffic_totals.upload_bytes+excluded.upload_bytes,
 download_bytes=node_traffic_totals.download_bytes+excluded.download_bytes,
 hysteria2_upload_bytes=node_traffic_totals.hysteria2_upload_bytes+excluded.hysteria2_upload_bytes,
 hysteria2_download_bytes=node_traffic_totals.hysteria2_download_bytes+excluded.hysteria2_download_bytes,
 last_activity_at=GREATEST(node_traffic_totals.last_activity_at,excluded.last_activity_at)`, names, uploads, downloads, b.ObservedAt); err != nil {
		return sanitized(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE node_traffic_state SET accounting_sequence=accounting_sequence+1,hysteria2_sequence=$1,hysteria2_observed_at=$2 WHERE singleton`, b.Sequence, b.ObservedAt); err != nil {
		return node.ErrUnavailable
	}
	return sanitized(tx.Commit(ctx))
}

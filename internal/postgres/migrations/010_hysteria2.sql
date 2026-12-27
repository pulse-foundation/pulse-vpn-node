-- Desired settings include the node-local CA key. The only persisted client
-- verifier is a SHA-256 digest of a high-entropy, independent password.
ALTER TABLE node_user_state ADD COLUMN hysteria2 jsonb
 CHECK (hysteria2 IS NULL OR (jsonb_typeof(hysteria2) = 'object'
   AND hysteria2 ?& ARRAY['enabled','ip','caCertificate','caPrivateKey']
   AND jsonb_typeof(hysteria2->'enabled') = 'boolean'));

ALTER TABLE node_users ADD COLUMN hysteria2_password_hash text UNIQUE
 CHECK (hysteria2_password_hash ~ '^[0-9a-f]{64}$');

-- Shared accounting epoch and sequence, independent collector checkpoints.
ALTER TABLE node_traffic_state
 ADD COLUMN hysteria2_generation text NOT NULL DEFAULT '',
 ADD COLUMN hysteria2_sequence bigint NOT NULL DEFAULT 0 CHECK (hysteria2_sequence >= 0),
 ADD COLUMN hysteria2_observed_at timestamptz;
ALTER TABLE node_traffic_totals
 ADD COLUMN hysteria2_upload_bytes bigint NOT NULL DEFAULT 0 CHECK (hysteria2_upload_bytes BETWEEN 0 AND upload_bytes),
 ADD COLUMN hysteria2_download_bytes bigint NOT NULL DEFAULT 0 CHECK (hysteria2_download_bytes BETWEEN 0 AND download_bytes);

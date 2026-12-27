-- Rename to prevent an old binary from loading a retained VLESS listener.
ALTER TABLE node_user_state DROP CONSTRAINT vless_connection_shape;
ALTER TABLE node_user_state RENAME COLUMN vless_connection TO tcp_connection;
UPDATE node_user_state
SET tcp_connection = jsonb_build_object('protocol','vless','vless',tcp_connection)
WHERE tcp_connection IS NOT NULL;
ALTER TABLE node_user_state ADD CONSTRAINT tcp_connection_shape CHECK (
  tcp_connection IS NULL OR (
    connection_initialized AND jsonb_typeof(tcp_connection) = 'object'
    AND (tcp_connection->>'protocol' IN ('vless','anytls')) IS TRUE
    AND jsonb_typeof(tcp_connection->(tcp_connection->>'protocol')) IS NOT DISTINCT FROM 'object'
  )
);

-- Mihomo needs the original password on every reload. Keep only the current
-- secret in the private database and a unique digest for every issued secret.
ALTER TABLE node_users
 ADD COLUMN anytls_password text CHECK (anytls_password IS NULL OR (anytls_password ~ '^[A-Za-z0-9_-]{43}$' AND NOT deleted)),
 ADD COLUMN activation_revision bigint CHECK (activation_revision > 0);
ALTER TABLE node_user_credentials
 ADD COLUMN anytls_password_hash text UNIQUE CHECK (anytls_password_hash ~ '^[0-9a-f]{64}$');

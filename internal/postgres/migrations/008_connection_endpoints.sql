-- One topology per node. Preserve the legacy RAW payload byte-for-byte as JSONB.
-- Renaming the column prevents older agents from silently ignoring XHTTP.
ALTER TABLE node_user_state DROP CONSTRAINT connection_settings_object;
ALTER TABLE node_user_state RENAME COLUMN connection_settings TO connection_endpoints;
UPDATE node_user_state SET connection_endpoints = jsonb_build_object(
  'schemaVersion', 1, 'rawId', 'raw', 'raw', connection_endpoints
) WHERE connection_endpoints IS NOT NULL;
ALTER TABLE node_user_state ADD CONSTRAINT connection_endpoints_shape CHECK (
  connection_endpoints IS NULL OR (
    connection_initialized AND
    (connection_endpoints @> '{"schemaVersion":1,"rawId":"raw"}'::jsonb) AND
    jsonb_typeof(connection_endpoints->'raw') IS NOT DISTINCT FROM 'object' AND
    (NOT (connection_endpoints ? 'xhttp') OR
      (connection_endpoints->'xhttp' @> '{"id":"xhttp"}'::jsonb))
  )
);

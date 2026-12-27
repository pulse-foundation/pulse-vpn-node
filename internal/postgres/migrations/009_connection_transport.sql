-- Schema 8 may contain a second live listener. Require explicit withdrawal
-- before dropping its descriptor. An idle node has no settings to convert.
DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM node_user_state
    WHERE connection_endpoints ? 'xhttp'
      AND connection_endpoints #> '{xhttp,enabled}' IS DISTINCT FROM 'false'::jsonb
  ) THEN
    RAISE EXCEPTION 'Disable XHTTP on schema 8 before migrating to a single transport';
  END IF;
END $$;

ALTER TABLE node_user_state DROP CONSTRAINT connection_endpoints_shape;
ALTER TABLE node_user_state RENAME COLUMN connection_endpoints TO vless_connection;
UPDATE node_user_state
SET vless_connection = (vless_connection->'raw') ||
    '{"transport":{"type":"raw","flow":"xtls-rprx-vision"}}'::jsonb
WHERE vless_connection IS NOT NULL;
ALTER TABLE node_user_state ADD CONSTRAINT vless_connection_shape CHECK (
  vless_connection IS NULL OR (
    connection_initialized AND
    jsonb_typeof(vless_connection) = 'object' AND
    vless_connection ?& ARRAY['listen','port','users','reality','transport'] AND
    vless_connection->'users' = '[]'::jsonb AND
    jsonb_typeof(vless_connection->'reality') = 'object' AND
    jsonb_typeof(vless_connection->'listen') = 'string' AND
    jsonb_typeof(vless_connection->'port') = 'number' AND
    jsonb_typeof(vless_connection->'transport') = 'object' AND
    jsonb_typeof(vless_connection #> '{transport,type}') IS NOT DISTINCT FROM 'string'
  )
);

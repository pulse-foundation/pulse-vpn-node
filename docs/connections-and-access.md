# VLESS connection and endpoints

A managed node has one logical VLESS connection, or no connection while idle. RAW TCP with
REALITY and Vision is mandatory after creation. An administrator may enable a second endpoint
for XHTTP with REALITY, mode `auto` and no flow. Both listeners run in one pinned Mihomo child.
Every active user can select either endpoint with the same UUID. New accesses inherit the same
set. Disablement, rotation, deletion and expiry apply to both. There are no per-endpoint users
or quotas. Accounting aggregates each tracker by credential identity, including retired identities.

## Management contract

Check `capabilities.connectionEndpointsVersion = 1` on authenticated `GET /api/v1/status`.
Legacy agents expose only the RAW descriptor. `GET /api/v1/connection` still returns verified RAW.
The [OpenAPI contract](../api/openapi.yaml) defines the managed endpoint resource.

`GET /api/v1/connection/endpoints` returns the desired set and the shared user/connection revision.
The applied revision refers to verified local application by this process. It starts at zero on
restart. The response includes `verifiedEndpoints` when the revisions differ or when local recovery
changes the verified topology at the same revision. When present, use this set for active listeners.
Only enabled entries are active. An empty array means no listener is verified. An idle response looks like this:

```json
{"schemaVersion":1,"revision":1,"appliedRevision":1,"endpoints":[]}
```

A configured node returns RAW first and includes XHTTP once created, even when disabled.
Illustrative public values:

```json
{
  "schemaVersion": 1,
  "revision": 8,
  "appliedRevision": 8,
  "endpoints": [
    {
      "id": "raw", "enabled": true, "protocol": "vless", "listenPort": 8443,
      "transport": {"type":"raw","flow":"xtls-rprx-vision"},
      "reality": {"publicKey":"<raw-public-key>","shortIds":["aabbccdd"],"serverNames":["target.example"]}
    },
    {
      "id": "xhttp", "enabled": true, "protocol": "vless", "listenPort": 8444,
      "transport": {"type":"xhttp","mode":"auto","path":"/example/"},
      "reality": {"publicKey":"<xhttp-public-key>","shortIds":["11223344"],"serverNames":["target.example"]}
    }
  ]
}
```

For `PUT /api/v1/connection`, a fresh key and the current revision can reassert identical RAW
settings while no XHTTP descriptor exists. This queues a new operation and preserves the REALITY
keys and short IDs. A different configuration or any saved XHTTP descriptor, including a disabled
one, returns 409. An exact retry of either PUT returns the original operation even if the port has
since become reserved. The port check applies to new RAW creates and XHTTP activations.

Send `PUT /api/v1/connection/endpoints/xhttp` with the current revision, bearer authorization
and a fresh `Idempotency-Key`. For example:

```json
{"expectedRevision":8,"enabled":false,"listenPort":8444,"transport":{"type":"xhttp","mode":"auto","path":"/example/"}}
```

The first enable generates a separate X25519 key and short ID. XHTTP inherits the RAW listen
address, destination and server names. The path consists of slash-delimited letters, digits,
hyphens or underscores with leading and trailing slashes, at most 128 characters. Port conflicts
with RAW, management or controller and unknown settings return 400. A stale revision, a reused
key with a changed request, missing RAW, disabling an absent endpoint or changing an enabled
endpoint's port/path returns 409. Disable with the saved settings and wait for application before changing settings or enabling again. A port now reserved for management can still be withdrawn. Keep the
same key and request for a retry. The response is the original operation, even after later edits.

A 202 response acknowledges durable intent. Poll its `Location` and compare the endpoint set and
revisions before using the public settings. A port occupied by another process can produce a
failed operation while RAW continues serving. The writer retries the latest intent. If a reload
fails, recovery uses the current users and verifies listener ownership. Never use a previous
configuration file to restore revoked credentials.

## Deployment and recovery

The default [Compose configuration](../compose.yaml) publishes only RAW. For an explicit XHTTP
deployment, reserve a separate TCP host port and add the commented mapping for container TCP 8444
to the node service. For example, public 443 maps to internal 8443 and public 8443 maps to internal
8444. Check host and container conflicts separately. XUDP uses the TCP transport. Keep management
on loopback and PostgreSQL and the core controller private. Recreating the container can interrupt
RAW sessions. The agent cannot change host ports or firewall rules.

Test each published endpoint independently with a compatible client and a real transfer before
distributing profiles. Controller success and port ownership only establish local application.
To withdraw XHTTP, stop distributing the profile, disable XHTTP, verify the operation and RAW
connectivity, then remove its mapping. The adapter rejects new flows and repeatedly closes XHTTP
trackers by listener name and connection ID. A pooled parent may outlive an empty tracker sample. Each activation gets a distinct internal listener name. Only current names and active users can start flows, including after re-enable.
Check existing and new streams with the deployed client. A maintenance restart also ends all RAW
sessions. The [local lab](live-users.md) uses pinned Mihomo v1.19.35, isolated targets and synthetic users.

Migration 008 wraps the existing RAW settings in `node_user_state.connection_endpoints` without
changing the user ledger or keys. SQL remains authoritative after the first startup-file import.
The previous column is removed so old agents cannot silently load partial topology. Schema 8
backups include both sets of private keys, even for disabled XHTTP. Protect backups as secrets.
Restore only to a fresh database and validate the expected topology and current revocations before
publishing ports. A schema 6 or 7 backup represents RAW only. Disabling XHTTP is the normal
feature rollback. Reverting the database or image requires a separate compatible recovery.

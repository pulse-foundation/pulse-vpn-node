# VLESS connection and transport

A managed node has one VLESS listener or starts idle. Choose RAW TCP with REALITY and Vision
or XHTTP with REALITY and mode `auto`. All users inherit the same transport. Changing it
preserves the internal address and port, REALITY key pair, destination, short IDs, server names,
UUIDs, revocations, expiry and traffic totals. Clients need a matching profile after the change.

## Management contract

Check `capabilities.connectionTransportVersion = 1` on authenticated `GET /api/v1/status`.
Use `capabilities.connectionTransports` (currently `["raw","xhttp"]`) to select a supported type.
The [OpenAPI contract](../api/openapi.yaml) describes the management routes.

`GET /api/v1/connection` returns the public descriptor for the verified listener and the
desired SQL settings. The shared revision includes user edits. The applied revision starts at
zero on agent startup. An idle managed node can return

```json
{"schemaVersion":1,"revision":1,"appliedRevision":1,"connection":null,"desiredConnection":null}
```

A configured node returns descriptors such as

```json
{
  "protocol": "vless",
  "listenPort": 8443,
  "transport": {"type":"xhttp","mode":"auto","path":"/pulse/"},
  "reality": {"publicKey":"<public-key>","shortIds":["aabbccdd"],"serverNames":["target.example"]}
}
```

RAW reports `{"type":"raw","flow":"xtls-rprx-vision"}`. File-only nodes return both
descriptors from the startup configuration with zero revisions. Managed nodes can report
a different desired transport during a pending or failed change. An uncertain reload
returns `connection: null` until the writer verifies a listener. Check both descriptors and
the revisions before using a profile. No descriptor exposes private material or users.

## Create or change the transport

Send `PUT /api/v1/connection` with the current revision, bearer authorization and a fresh
`Idempotency-Key`. To create XHTTP directly, send

```json
{
  "expectedRevision": 1,
  "transport": {"type":"xhttp","mode":"auto","path":"/pulse/"},
  "listenPort": 8443,
  "reality": {"destination":"target.example:443","serverNames":["target.example"]}
}
```

For RAW creation use `{"type":"raw"}`. An identical reassertion with a fresh key and the
current revision queues an operation and preserves the REALITY material. Different settings
require an explicit transport change. Use `PUT /api/v1/connection/transport` with

```json
{"expectedRevision":8,"transport":{"type":"xhttp","mode":"auto","path":"/pulse/"}}
```

To roll back, fetch the latest revision and send the same route with `{"type":"raw"}` and a
new key. The writer uses the latest users, including any intervening revocations. The XHTTP
path consists of slash-delimited letters, digits, hyphens or underscores with leading and
trailing slashes, at most 128 characters. Unknown settings, invalid transports and reserved
ports return 400. A stale revision, a reused key with a changed request, different singleton
creation settings, conversion before creation or pending recovery returns 409. Keep the
same key and payload for an exact retry to recover the original operation.

A 202 acknowledges durable intent. Poll its `Location` and compare the descriptors and
revisions. The writer retries failed intent without selecting another transport. If a candidate
fails before reload, the previous verified listener can still serve. After an ambiguous reload
the agent reports uncertainty and retries the latest snapshot.

## Deployment and verification

[Compose](../compose.yaml) publishes TCP 443 to internal TCP 8443 for either transport.
XUDP uses the same TCP connection. Keep management on loopback and PostgreSQL and the
controller private. The agent cannot change host ports or firewall rules.

Plan for interruption during conversion. The adapter validates the candidate, withdraws
the previous listener and verifies port release before binding the new listener in the same Mihomo process. A new activation gets a distinct listener name. Rules allow
flows only from that activation and active identities. Listener verification and session cleanup progress independently. Repeated sweeps close retired trackers by
listener name and connection ID. Pooled parents may outlive an empty tracker sample. Test a real
transfer with the new profile and rejection of the old one before distributing profiles. Local
verification establishes listener ownership and reachability inside the container. The
[local lab](live-users.md) uses pinned Mihomo v1.19.35 and synthetic users.

## Upgrade and restore

Migration 009 replaces the schema 8 wrapper with `node_user_state.vless_connection`.
For experimental schema 8, disable XHTTP using the old agent and verify withdrawal before
upgrading. Migration and restore reject an active XHTTP descriptor. An absent or disabled
descriptor preserves RAW and drops the unused XHTTP material. Schema 7 upgrades through
008 and 009 without changing the user ledger or RAW keys.

Migration 010 leaves VLESS settings unchanged and adds optional [Hysteria 2](hysteria2.md).
Logical backups use format 1, schema 10 and retain the external field `state.connection_settings`. They include the active connection secrets. Protect
them as secrets and restore to a fresh migrated database. Schemas 6 and 7 restore as RAW.
Verify the expected transport and current access policy before publishing the listener.

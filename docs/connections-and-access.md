# TCP connection and protocol

A managed node has one TCP listener or starts idle. Choose VLESS over RAW with REALITY and Vision,
VLESS over XHTTP with REALITY and mode `auto`, or AnyTLS over TLS. All users inherit the same transport. Changing it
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

## Select the TCP protocol

Check `capabilities.tcpProtocolVersion = 1` and `tcpProtocols = ["vless","anytls"]`.
Send `PUT /api/v1/connection/tcp` with the same authorization, revision and idempotency
requirements as the legacy VLESS requests below. Use the existing internal port.

```json
{"expectedRevision":8,"protocol":"anytls","listenPort":8443,"ip":"192.0.2.1",
 "credentials":[{"name":"alice","uuid":"<current-uuid>","anytlsPassword":"<password>"}]}
```

Use the public IPv4 or IPv6 address. Supply a separate password for each current user missing
one, including disabled users. Generate 32 random bytes per access and encode as canonical
unpadded base64url. The node checks each name and UUID atomically. Activation preserves
the UUID, enablement, policy, credential revision and accounting. An existing password must
match. The node retains the current original password in its private database for Mihomo
restart and a unique SHA-256 digest for every issued password. Rotation and deletion clear
retired originals. Protect database volumes, runtime files and backups as credentials.

The public descriptor is `{"protocol":"anytls","listenPort":8443,"tls":{"ip":"192.0.2.1","caCertificate":"<PEM root>"}}`.
The agent generates a dedicated CA and sends the leaf and root chain. The leaf has an IP SAN
and renews before expiry. Verify the IP and pin the SHA-256 fingerprint of the DER root in
Mihomo using `fingerprint` and `name-cert-verify`. For sing-box, set `tls.server_name` to the IP
and supply the root PEM in `tls.certificate`. Keep verification enabled. An active listener
rejects IP changes. After selecting VLESS, reactivation can use a new IP under the same CA.

To select VLESS again send

```json
{"expectedRevision":9,"protocol":"vless","listenPort":8443,"transport":{"type":"raw"}}
```

Supply `reality` as below on first VLESS creation. Later requests reuse the stored material.
Both protocol choices preserve the independent [Hysteria 2](hysteria2.md) listener.
Run `go test -tags=integration -count=1 -timeout=30m -v ./tests/integration -run '^TestNode/AnyTLS$'`
for the isolated Mihomo and Hysteria 2 scenario.

## Legacy VLESS operations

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

[Compose](../compose.yaml) publishes TCP 443 to internal TCP 8443 for either protocol.
XUDP uses the same TCP connection. Keep management on loopback and PostgreSQL and the
controller private. The agent cannot change host ports or firewall rules.

Plan for interruption during conversion. The adapter validates the candidate, withdraws
the previous listener and verifies port release before binding the new listener in the same Mihomo process. A new activation gets a distinct listener name. Rules allow
flows only from that activation and active identities. Listener verification and session cleanup progress independently. Repeated sweeps close retired trackers by
listener name and connection ID. Pooled parents may outlive an empty tracker sample. Test a real
transfer with the new profile and rejection of the old one before distributing profiles. Local
verification establishes listener ownership and reachability inside the container. The
[local lab](live-users.md) uses pinned Mihomo v1.19.36 and synthetic users.

## Upgrade and restore

Migration 009 replaces the schema 8 wrapper with `node_user_state.vless_connection`.
For experimental schema 8, disable XHTTP using the old agent and verify withdrawal before
upgrading. Migration and restore reject an active XHTTP descriptor. An absent or disabled
descriptor preserves RAW and drops the unused XHTTP material. Schema 7 upgrades through
008 and 009 without changing the user ledger or RAW keys.

Migration 010 leaves VLESS settings unchanged and adds optional [Hysteria 2](hysteria2.md).
Migration 011 wraps the former VLESS settings in `node_user_state.tcp_connection` and retains
inactive trust material separately from the active descriptor. Older agents cannot read this schema.
Logical backups use format 1, schema 11 and retain the external field `state.connection_settings`.
They include both protocols' trust material and current AnyTLS credentials. Complete restore
intent for active AnyTLS must supply each current user's `anytlsPassword`. Include retained passwords for unchanged UUIDs even if VLESS is active. Protect
them as secrets and restore to a fresh migrated database. Schemas 6 and 7 restore as RAW.
Verify the expected transport and current access policy before publishing the listener.

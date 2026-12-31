# Optional Hysteria 2

A PostgreSQL-managed node can serve Hysteria 2 over QUIC next to its one TCP listener.
It starts disabled, including after migrating schema 9 to 10. A TCP protocol change preserves the UDP listener, its trust material and ongoing sessions. The user name, access policy, operation revision and lifetime totals are shared.
A file-only instance has no Hysteria 2 API.

## Deployment

The agent runs the pinned server inside the node container. Keep TCP 443 mapped to 8443
for VLESS or AnyTLS. For Hysteria 2 add a single UDP binding to the node service in the deployment
Compose file. Use the intended public address family, for example `0.0.0.0:443:8443/udp`
for IPv4 or `[::]:443:8443/udp` for IPv6. Allow this UDP port in the host and provider
firewalls. Provision 256 MiB and 128 PIDs for the node
(`PULSE_NODE_MEMORY_LIMIT=256m`, `PULSE_NODE_PIDS_LIMIT=128` in the supplied Compose).
The container may need recreation, interrupting TCP sessions. Keep the management API, PostgreSQL,
Mihomo controller, HTTP Auth and statistics private. The two Hysteria 2 loopback services use distinct TCP ports from 19091–19094,
skipping the management, controller and desired TCP ports.

Use the authenticated management API over the existing SSH tunnel. Check
`capabilities.hysteria2Version: 1` on `GET /api/v1/status`. When the optional service is
enabled, `capabilities.hysteria2Ready` reports its last local check. A failure there leaves
management and TCP available. Read `GET /api/v1/hysteria2` for desired `enabled`, current
`revision`, `appliedRevision`, local `ready`, public `ip`, `caCertificate` and running
`version`. The latter appears only when ready. IP and CA remain after disable. Changing the IP requires disabling the listener first.

Back up the node first. With a configured TCP connection, send `PUT /api/v1/hysteria2`
with an `Idempotency-Key`, the current `expectedRevision`, `enabled: true`, the literal
public `ip`, and `credentials` for existing users missing Hysteria 2 passwords. Each
entry contains `name`, the current `uuid` and `hysteria2Password`. Include disabled users
too. The controller generates and retains a separate 32-byte random password per access,
encoded as 43 unpadded base64url characters. Use a separate password from AnyTLS. Never reuse the VLESS UUID. Node stores a
SHA-256 verifier of the ASCII password. A mismatched UUID or existing password rejects
the entire operation. Retry with the same body and key after an uncertain acknowledgement.

Wait for the shared operation to apply and verify the listener with a real external client
before distributing profiles. Test TCP and UDP payloads through both protocols. A local
readiness check verifies the owned UDP socket and authenticated statistics endpoint, without
proving public UDP reachability. To roll back, withdraw the profiles, send
`enabled: false` with the current revision and a new key, omitting `ip` and `credentials`.
Wait for the operation and verify the listener is gone before removing UDP publication.

## Clients and access

Use the password alone as the Hysteria 2 authentication string. The node generates a private
P-256 CA and issues an IP SAN leaf with the complete chain. Leaf keys change on startup and
the agent renews the leaf before expiry under the same CA. The CA lasts ten years. Plan a
new trust anchor and client profile rollout before the final month of its lifetime.

For Mihomo v1.19.36, use the SHA-256 fingerprint of the CA certificate DER and set
`name-cert-verify` to the server IP. For sing-box, set `tls.certificate` to the public CA PEM
and `tls.server_name` to the IP. Keep TLS verification enabled. A leaf fingerprint would
break after restart.

Creation and rotation require `hysteria2Password` while enabled. They may also supply it
while disabled. Rotating to a new UUID without a password while disabled clears the old verifier.
Retrying with the current UUID preserves the verifier and any supplied password must match.
Ordinary edits preserve the password. Re-enabling requires a verifier for every current user.
A disabled, deleted, expired or recovery-held access cannot establish a new session.

HTTP Auth checks current SQL intent and the local policy on each admission. A database
failure rejects new admissions. Each accepted QUIC connection has a unique ID.
The agent requests a targeted kick on revocation, rotation or expiry and retries incomplete
requests. A kick may leave an idle connection visible until the next transfer. Repeated
control failures stop only the Hysteria 2 child. Known deadlines continue to apply during a
database outage. No user operation needs a child restart in normal service. A managed Mihomo crash
restarts only that child, preserving Hysteria 2 sessions and accounting.

## Recovery

Protect database exports as secrets. Schema 10 stores the CA key and public certificate
in `state.hysteria2`, the password verifier in each user and protocol subtotals in
`trafficTotals`. It excludes live sessions and controller secrets. Verify the expected
IP and CA before restoring an enabled listener. Set `currentIntent.hysteria2Enabled`
explicitly to prevent a stale backup from reversing a later disable. Enabling on restore
requires a compatible CA in the backup and a matching current password for every user.
An incomplete recovery prevents Hysteria 2 admission. Older backups restore disabled.
Enable separately after successful recovery and recheck the new trust anchor.
See [traffic accounting](traffic.md) for collection limits and [recovery](architecture.md)
for retirement and holds.

Run the isolated, synthetic Docker scenario with
`go test -tags=integration -count=1 -timeout=30m -v ./tests/integration -run '^TestNode/Hysteria2$'`.
The isolated peers use internal networks and local destinations.

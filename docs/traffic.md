# Approximate per-user traffic

Traffic accounting is available in PostgreSQL-managed mode. It uses the pinned Mihomo
v1.19.36 and optional Hysteria 2 v2.14.1 without core patches or public controller ports.
Run the explicit `migrate` command before starting the updated agent (the managed Compose migration
service does this). Migration `002_traffic.sql` adds totals and checkpoints without modifying `001_users.sql`.
Use the same local managed setup described in [live users](live-users.md).

## Hysteria 2

Migration 010 adds independent generation and sequence checkpoints for Hysteria 2.
Both sources share one accounting epoch and monotonically increasing export sequence.
The lifetime byte totals include both protocols. When the latest Hysteria 2 sample is
available and fresh, the optional user field `hysteria2` contains its lifetime
`uploadBytes` and `downloadBytes`, and `onlineSessions` counts authorized QUIC connections.
Subtract the Hysteria 2 subtotal to obtain Mihomo bytes. `live` remains specific to Mihomo.
A stale or unavailable session observation omits the Hysteria 2 field. Once disable
is confirmed, the historical subtotal remains available with zero online sessions.

The Hysteria 2 collector reads `/online` then `/traffic?clear=1` every two seconds.
It attributes tx to upload and rx to download. Each batch is committed with its sequence,
activity and totals. On uncertain commit the same batch is retried before the next read.
A lost clear response or crash before commit can lose bytes. The agent reports observed gaps
in its logs. A restart changes only that source's generation. Backups preserve totals
and omit live checkpoints and session IDs.

## API

`GET /api/v1/traffic` requires the usual node bearer token. It reads PostgreSQL, never initiates a core
poll. The response contains at most 1,024 users, including disabled users. It exposes neither VPN
credentials nor connection destinations. Byte totals and `resetCount` are decimal strings so JavaScript
consumers do not silently lose integer precision. The OpenAPI contract is in `api/openapi.yaml`.

```json
{
  "approximate": true,
  "pollIntervalSeconds": 2,
  "state": "collecting",
  "stale": false,
  "observedAt": "2026-10-30T12:00:00Z",
  "users": [{"name": "example", "enabled": true, "uploadBytes": "1024", "downloadBytes": "8192", "lastActivityAt": "2026-10-30T11:59:58Z", "live": {"observedAt": "2026-10-30T12:00:00Z", "uploadBytesPerSecond": 0, "downloadBytesPerSecond": 0, "activeConnections": 1}}],
  "resetCount": "0",
  "skippedConnections": 0
}
```

Upload means client to destination; download means destination to client. These are VPN payload
TCP/UDP bytes, not VPS interface traffic or a billable wire-byte total. The direction comes
from the pinned [Mihomo trackers](https://github.com/MetaCubeX/mihomo/blob/v1.19.36/tunnel/statistic/tracker.go).

`observedAt` is the latest persisted sample time across the two current generations. It is
`null` before either source has a sample. `hysteria2ObservedAt` accompanies fresh Hysteria 2
session counts and is omitted for disabled or unavailable observations. `state` and `stale`
describe Mihomo independently of Hysteria 2. `state` is `starting`, `collecting` or `degraded`. A failed poll/commit reports a generic
error without refreshing the observation time. `stale` becomes true if there is no saved sample or it
is older than ten seconds or in the future. Recent saved data can remain non-stale while the collector reports degraded.
An unavailable database or unconfigured accounting returns HTTP 503, not zeros. Core readiness remains
separate on `/api/v1/status`.

Each user's `lastActivityAt` is the latest committed observation time at which an accepted
upload or download byte delta was positive. A newly observed connection with positive counters
also counts; its timestamp is when Node observed it, not when those packets were sent.
Idle/zero-byte connections, discarded samples, unknown attribution and pure counter rebaselines
do not advance it. A positive delta in either direction counts even when the other direction resets.
The value is an RFC3339 timestamp or explicit `null` when no activity has been recorded. It is
independent of the snapshot-wide `observedAt` and does not indicate online/offline status.

Migration `007_last_activity.sql` adds the nullable field without reconstructing historical activity
from old totals or checkpoints. Apply migrations through the normal managed Compose upgrade.
The date is committed atomically with traffic totals and survives core/container restart, checkpoint
pruning, credential rotation and disabling access. Like totals, a deleted identity's date remains
hidden and is retained if that stable name is recreated. Backward clock changes never lower it.
Logical backups use schema 11. Schema 6 and 7 backups retain their RAW connection on restore.
Schema 6 has unknown activity. Older Node versions cannot restore schema 11 backups or operate on
the upgraded database. Transport changes retain the same user totals and accounting epoch.

The same user field is included in the heartbeat's `trafficSnapshot` sent to Pulse. The panel must
ingest and display it; Node does not add UI. Treat it as approximate observed activity: background
traffic counts, shared credentials combine devices, short-lived connections may be missed, and
database/collection outages can delay or lose observations. `null` does not prove the user never
used VPN, especially for users that existed before this migration.

## Current rates and connections

Each user also carries nullable `live` data in both the API and heartbeat. Its `observedAt`
is the source measurement time, not the API read or transmission time. Upload/download
rates are approximate payload **bytes per second**, averaged over the actual interval between
consecutive successful observations. `activeConnections` counts attributed Mihomo connections
in that sample (0–16,384), not devices, sessions in an application, or an online status.
Credential rotation and retained revoked identities resolve to the same stable user.
Unknown identities never contribute to another user's measurements.

The first successful sample can report the count but has null rates. Counter decreases,
changed connection start times, backward/nonadvancing timestamps, collection gaps over ten
seconds, skipped accounting, and lost continuity produce null rates. Newly visible connections
that started before the preceding observation also produce null rates: their old cumulative
bytes must not become a current speed spike. Disappeared connections may have unobserved final
bytes, so that user's transition interval has unknown rates; a subsequent observed idle
interval can report zero. A connection born within the interval contributes its observed
cumulative bytes over the full interval, not an instantaneous speed since connection start.

This data and its rate baseline exist only in bounded memory, with no schema migration or
backup history. A failed read/poll/commit clears the baseline; uncertain commits and replays
cannot publish a new live observation. After recovery, count is available and rates need a
second successful sample. Live data is paired only with the matching committed accounting
epoch and sequence. It becomes `null` on stale/future snapshots, after collection failure,
or when the durable snapshot no longer matches. API reads never poll the core. A receiver
must keep `live.observedAt` and apply its own freshness policy rather than interpreting an
old zero as current idleness.

## Collection and recovery

One application-owned loop reads live connection counters, saves an ordered snapshot, then waits two
seconds. Slow/failed attempts increase the effective interval. Reads and writes have deadlines, and
shutdown cancels and joins the collector. No collector error restarts or stops the VPN core.

PostgreSQL serializes samples and atomically commits counter deltas, checkpoints and sequence. Duplicate
or older sequences do nothing; ambiguous commit retries reread committed state. Durable totals never depend on the memory-only
rate baseline. On DB recovery, surviving connections contribute the difference from their last durable
checkpoint. Totals survive container/core restart; a confirmed new child gets a new random generation
and counts new connections from zero. The current lifecycle does not adopt an existing orphan core.
Starting a new collector against an unverified existing process is unsupported. One node process owns
each database; this is not multi-agent leader election.

The stable accounting key is `node_users.name`. Disabled identities retain their totals; deleted
identities remain hidden accounting tombstones. Credential generation runtime names map back to this
key, so rotation and late revoked sessions preserve totals. Recreating a deleted name with a fresh
UUID preserves history; retired UUIDs cannot be reused. Renaming and hard deletion are unsupported.
Unknown/empty attribution is skipped rather than
assigned to another user. A newer observation whose counter decreases adds zero in that direction and
replaces that checkpoint; a changed connection start time rebaselines both directions. `resetCount`
records these events. Integer overflow rejects the whole sample instead of wrapping totals.

## Deliberate limits

- Connections that close between polls, their final bytes, and sessions lost during a DB outage can
  be missed. No finite accuracy percentage is promised; short-lived workloads can be substantially undercounted.
- Snapshots are limited to 16,384 connections and 8 MiB. Oversized or malformed responses fail the
  whole poll and leave the last committed data intact.
- At most 131,072 checkpoints are kept. New connections beyond that cap are skipped while existing
  checkpoints continue advancing. Disappeared connections are retained for at least 24 hours.
- A monotonic cutoff, advanced only when checkpoints are actually pruned, prevents a forgotten connection from being counted from zero again.
  New-to-the-collector connections whose start predates that cutoff are conservatively skipped.
  Active tracked connections can live longer than 24 hours and continue accumulating normally.
- `skippedConnections` is the number skipped in the latest saved sample (unknown identity, cutoff
  or capacity); it is not a count of lost bytes or of connections never seen between polls.

This is operational visibility, not strict quotas or billing. VPS telemetry and its planned 15-minute
memory buffer are a separate subsystem and are not implemented by this collector.

## Local acceptance

```sh
go test -tags=integration -count=1 -timeout=30m -v ./tests/integration -run '^TestNode/Traffic$'
```

The disposable lab uses PostgreSQL and pinned Mihomo server/clients on internal Docker networks,
synthetic identities and local targets. It checks directional TCP/UDP accounting, independent users,
repeated reads/polls, database failure/recovery, disabled-user retention and container restart.
No existing VPN profile, production server, public target or host-published test port is used.

### Measuring short TCP exchanges

Use the same isolated lab to compare completed transfers with persisted user totals on RAW,
XHTTP and AnyTLS. The optional flag takes 1–10,000 sequential connections per transport
and defaults to zero (disabled).

```sh
go test -tags=integration -count=1 -timeout=30m -v ./tests/integration -run '^TestNode/(Traffic|Transport|AnyTLS)$' -traffic-probe-flows=240
```

Each exchange uploads 4,104 bytes including the target's eight-byte length header and
downloads 16,384 verified bytes. The probe first requires exact counts with a connection
held open. It then measures a second exchange on that connection followed by immediate
close (`tail`), and a series of fresh connections closed after one exchange each (`short`).
The report gives elapsed transfer time and accounted/sent bytes per direction. It compares
settled API totals before and after each phase, checks the other user and requires unchanged
accounting epoch, reset count and fresh Hysteria 2 subtotals when enabled. Each phase waits
for three new Mihomo observations with equal totals. The user's `live.observedAt` identifies
these polls even when Hysteria 2 advances the combined timestamp. Only persisted totals
supply the byte counts.

The result depends on how the transfers overlap actual collector polls. Repeat the run to
compare samples. Missing bytes are reported even when the probe passes. A failed transfer,
overcount or unexpected change in the other user's totals fails the probe. The measurement
covers this local TCP workload only.

Mihomo v1.19.36 serves active trackers through [HTTP and WebSocket connections](https://github.com/MetaCubeX/mihomo/blob/v1.19.36/hub/route/connections.go).
The [upstream proposal #3127](https://github.com/MetaCubeX/mihomo/pull/3127) changes WebSocket
snapshots only. Node polls HTTP. The proposed stream includes closed trackers without a
closed marker, so using these entries as active connections would inflate live counts.

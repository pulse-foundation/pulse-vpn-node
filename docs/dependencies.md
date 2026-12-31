# Pinned runtime dependencies

The local image combines an independent Go agent with unchanged Mihomo and Hysteria 2 executables.
No core code is embedded or copied into the agent module. Dockerfile pins all input images by digest.

| Component | Version / source |
| --- | --- |
| Go toolchain | 1.27.5, from the pinned `golang:1.27-bookworm` image |
| Mihomo | [v1.19.36 source](https://github.com/MetaCubeX/mihomo/tree/v1.19.36), binary from the pinned `metacubex/mihomo:v1.19.36` image |
| Hysteria 2 | [v2.14.1 source](https://github.com/apernet/hysteria/tree/app/v2.14.1), binaries from the [official release](https://github.com/apernet/hysteria/releases/tag/app%2Fv2.14.1) |
| Runtime base | Pinned `alpine:3.25` image (3.25.1) |

Mihomo's source archive for this version is available at
[v1.19.36 archive](https://github.com/MetaCubeX/mihomo/archive/refs/tags/v1.19.36.tar.gz).
Its upstream license and notices remain applicable; see its
[LICENSE](https://github.com/MetaCubeX/mihomo/blob/v1.19.36/LICENSE).
Hysteria 2 uses the [MIT license](https://github.com/apernet/hysteria/blob/app/v2.14.1/LICENSE.md).
The image includes that license and verifies each official Linux binary by SHA-256 during the build.

- amd64 `365d2ad2c8c3c5318930ed85f9ed2c204154af4159da327d44253f66fc200115`
- arm64 `01dc94b66fbe0b59e8ccfcc9884bf86436f705aa85d5ad91b41e4392edc2ac18`

The Go toolchain and standard library retain their [Go license](https://go.dev/LICENSE).
Alpine packages retain their respective licenses. The agent is GPLv3; see `LICENSE` in this directory.

The runtime and integration lab Dockerfiles pin BusyBox 1.38.0-r13 and OpenSSL 3.5.10-r0
from Alpine's signed 3.25 repository. Trivy 0.77.0 detected CVE-2026-124747 in the base image's
BusyBox 1.38.0-r9, including busybox-binsh and ssl_client. Alpine fixed it in 1.38.0-r12.
The stable repository may retire older APK revisions. Update the package pins together when needed,
or remove them once a refreshed base image includes the fixes. Run the OS package gate after either change.
Before switching to a newer Alpine series, verify that Trivy's database detects known findings for it.

This is a local development image, not a published release. Before distribution, package the required
license notices and corresponding-source materials for the exact shipped dependencies and build.
For a core/toolchain upgrade, update pins, runtime version verification and compatibility evidence
together. CI selects Go from `go.mod`; both Docker builders check their actual Go version against
that same directive before building. Update the module and both image pins together. A successful
idle startup is not evidence of VLESS/REALITY compatibility.

The local VLESS/REALITY acceptance test uses v1.19.36 for both server and client, RAW with Vision, XHTTP with REALITY, and XUDP. It verifies HTTP/HTTPS payload integrity, UDP echo, invalid credentials, occupied-port
rejection and no direct fallback after node shutdown. See [test instructions](local-reality.md).
This evidence does not cover production routing, filtering, mobile app builds or core upgrades.

User management uses pgx v5.14.1 (MIT, github.com/jackc/pgx) with exact transitive versions/checksums
in go.mod/go.sum. Local Compose pins PostgreSQL 17.12 on Alpine 3.25 by image digest. PostgreSQL is a separate
service, not embedded in the agent image. See [live user tests](live-users.md).

## CI actions

GitHub Actions dependencies are pinned by full commit SHA in `.github/workflows/`. The version
comments identify the reviewed release; update both the SHA and comment together. The publication
job uses Docker Buildx v0.39.1. Native Ubuntu 24.04 runners cover amd64 and arm64; their managed OS
images are updated by GitHub. Local workflow syntax was checked with actionlint v1.7.12.

## Automated security checks

Dependabot proposes weekly Go module, Docker and GitHub Actions updates. The CI workflow also
runs every Monday and can be started manually; scheduled runs use the default branch. Updates
are reviewed, never automatically merged or deployed. Keep the server/client Mihomo pins aligned
and update the corresponding source/license references after compatibility tests.

The shared verification workflow runs pinned govulncheck against the agent source and Trivy against
the exact tested node image (including both core binaries) and the PostgreSQL image from Compose.
The unfiltered JSON inventories and readable High/Critical reports are saved as
`security-reports-amd64` and `security-reports-arm64` artifacts for 30 days, including failed runs.
High/Critical counts appear in the job summary and workflow warnings.

For the Node image we build, the gate blocks High/Critical **OS package** findings with a vendor fix available, using
Trivy's native `--pkg-types os --ignore-unfixed` filters only for the gate. The full inventory is
not filtered. Scanner, registry, database and report failures remain fatal before image upload.
The agent's source and transitive dependencies remain protected by mandatory govulncheck.

The workflow compares the resolved deployment and lab database pins and the lab client image
against the Dockerfile core stage. For each bundled Mihomo and Hysteria 2 executable, it requires
a Go package inventory at the installed path, saves that inventory separately and reports High
and Critical counts. A missing inventory or a Critical finding in either executable fails the
build. High findings trigger warnings. Unfixed OS advisories remain review items.
The ready-made PostgreSQL service image is fully scanned
in advisory mode, including OS findings: a fixed distro package does not mean a compatible
updated vendor image has been published. The workflow explicitly selects `built-image` for
Node and `upstream-image` for PostgreSQL; unknown modes fail. Do not classify our Node build
as upstream to bypass the OS gate. A fixed Go library version does
not mean a compatible fixed Mihomo binary has been released. Do not fork the core or override
its dependencies just to satisfy the inventory scanner. There are no per-CVE baselines, expiry
extensions, blanket ignore files or continue-on-error bypasses.

Review weekly reports even when CI is green: new Critical findings, applicable remotely
exploitable issues and available vendor fixes need prompt triage and may require holding a
release. Passing CI means the automated gates passed, not that the complete image is free of
known vulnerabilities. GitHub Actions failure notifications cover blocking findings and scanner
errors; advisory warnings alone do not generate failure notifications. No VPS daemon is added.
Run `node --test scripts/scan-image.test.mjs` to check gate failure and report preservation.

The v0.7.1 amd64 inventory reported High findings in Mihomo and Hysteria 2 and a Critical
finding in the PostgreSQL image's bundled `gosu`. Review the new release's reports on both
architectures. The service image scan requires a separate `gosu` inventory and warns on High/Critical findings under the same advisory policy.

The PostgreSQL service is a separate image: changing the Node release alone does not update it.
Consumers that generate their own Compose must adopt the reviewed database digest separately.
For an existing PostgreSQL 17 installation, take and verify a full backup before updating.
Keep the same data volume and confirm the same cluster identity and healthy database before
running migrations. Check for collation changes and review the [17.12 migration notes](https://www.postgresql.org/docs/17/release-17-12.html)
for affected indexes and backup guidance. A major upgrade requires a separate migration.

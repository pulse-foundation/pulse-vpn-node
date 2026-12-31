#!/usr/bin/env bash
# Full inventory is advisory; owned builds also gate fixable OS High/Critical findings.
set -euo pipefail

test "$#" -ge 3
image=$1
report=$2
mode=$3
shift 3
case "$mode" in
  built-image) ;;
  upstream-image)
    test "$#" -eq 0
    if [[ "$image" == postgres:17-alpine@sha256:* ]]; then set -- gosu; fi
    ;;
  *) echo 'Expected built-image or upstream-image scan mode' >&2; exit 2 ;;
esac
mkdir -p "$(dirname "$report")"

# Never filter the saved inventory. A scanner/registry/database failure is fatal.
trivy image --scanners vuln --format json --exit-code 0 --timeout 10m \
  --output "$report.json" "$image"
trivy convert --format table --severity HIGH,CRITICAL --output "$report.txt" "$report.json"
cat "$report.txt"

# Keep the original inventory intact. The binary gate applies only to the
# explicitly bundled executables, independently of the OS gate.
status=0
for binary in "$@"; do
  target="usr/local/bin/$binary"
  inventory="$report.$binary.json"
  jq -e --arg target "$target" '
    [.Results[] | select(.Class == "lang-pkgs" and .Type == "gobinary" and .Target == $target)]
    | if length == 1 and (.[0].Packages | length) > 0 then .[0] else error("Missing binary inventory: " + $target) end
  ' "$report.json" > "$inventory" || { status=1; continue; }
  high=$(jq '[.Vulnerabilities[]? | select(.Severity == "HIGH")] | length' "$inventory")
  critical=$(jq '[.Vulnerabilities[]? | select(.Severity == "CRITICAL")] | length' "$inventory")
  line="$binary: $high High, $critical Critical"
  echo "$line"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '%s\n\n' "$line" >> "$GITHUB_STEP_SUMMARY"; fi
  if [ "$high" -gt 0 ] || [ "$critical" -gt 0 ]; then
    echo "::warning title=Bundled binary findings::$line"
  fi
  if [ "$critical" -gt 0 ] && [ "$mode" = built-image ]; then
    echo "::error title=Critical bundled binary findings::$line"
    status=1
  fi
done

findings=$(jq '[.Results[]?.Vulnerabilities[]? | select(.Severity == "HIGH" or .Severity == "CRITICAL")] | length' "$report.json")
if [ "$findings" -gt 0 ]; then
  echo "::warning title=Image security findings::$image has $findings High/Critical findings. Review the security-reports artifact; see the separate bundled binary gate."
fi
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  {
    printf '\n### Image security: `%s`\n\n' "$image"
    printf 'High/Critical findings: **%s**. Full inventory and readable reports are in the security-reports artifact.\n\n' "$findings"
    printf 'Policy: `%s`. Upstream findings require review; see the complete report even when CI passes.\n' "$mode"
  } >> "$GITHUB_STEP_SUMMARY"
fi

# A fixed distro package does not mean the vendor published a fixed service image.
if [ "$mode" = upstream-image ]; then
  exit "$status"
fi

# Use Trivy's package classification and vendor fix information, not a CVE allowlist.
trivy image --scanners vuln --pkg-types os --ignore-unfixed --severity HIGH,CRITICAL \
  --exit-code 1 --timeout 10m --output "$report.os-gate.txt" "$image" || status=$?
if [ -f "$report.os-gate.txt" ]; then
  cat "$report.os-gate.txt"
fi
exit "$status"

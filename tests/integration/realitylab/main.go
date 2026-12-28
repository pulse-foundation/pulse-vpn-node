// Test-only fixture binary. It is never included in the agent runtime image.
package main

import (
	"fmt"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
	"net/http"
	"os"
	"strings"
)

const fixtureDir = "/fixtures"

func main() {
	var err error
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "expected fixture command")
		os.Exit(1)
	}
	switch os.Args[1] {
	case "backup-setup":
		err = backupSetup()
	case "backup-held":
		err = backupHeld()
	case "backup-release":
		err = backupRelease()
	case "backup-revoked":
		err = backupRevoked()
	case "transport-configure":
		err = configureTransports()
	case "transport-live":
		err = liveTransports()
	case "transport-persist":
		err = persistedTransport()
	case "transport-create":
		err = managedConfigure(xhttp)
	case "transport-probe":
		err = probeXHTTP()
	case "hy-legacy-port":
		err = hyLegacyPort()
	case "anytls-setup":
		err = anyTLSSetup()
	case "anytls-live":
		err = anyTLSLive()
	case "anytls-persist":
		err = anyTLSPersist()
	case "hy-setup":
		err = hySetup()
	case "hy-mihomo-crash":
		err = hyMihomoCrash()
	case "hy-live":
		err = hyLive()
	case "hy-persist":
		err = hyPersist()
	case "hy-disable":
		err = hyDisable()
	case "generate":
		err = generate()
	case "managed-idle":
		err = writeFile("server.json", []byte("null\n"))
	case "managed-create-failure":
		err = managedCreateFailure()
	case "managed-still-failed":
		err = managedCreationResult(false)
	case "managed-recovered":
		err = managedCreationResult(true)
	case "managed-configure":
		err = managedConfigure(node.TransportInput{Type: "raw"})
	case "managed-lifecycle":
		err = managedLifecycle()
	case "managed-persist":
		err = managedPersist()
	case "target":
		err = serveTarget()
	case "target-health":
		err = targetHealth()
	case "traffic-raw", "traffic-anytls":
		err = trafficAccuracy(strings.TrimPrefix(os.Args[1], "traffic-"))
	case "traffic-live":
		err = liveTraffic()
	case "traffic-persist":
		err = persistedTraffic()
	case "expiry-before-stop":
		err = expiryBeforeStop()
	case "expiry-live":
		err = liveExpiry()
	case "expiry-persist":
		err = persistedExpiry()
	case "users-live":
		err = liveUsers()
	case "users-persist":
		err = persistedUsers()
	case "telemetry-live":
		err = liveTelemetry()
	case "telemetry-persist":
		err = persistedTelemetry()
	case "vpn-profile":
		var client *http.Client
		client, err = proxyClient(os.Getenv("REALITY_TEST_PROXY"))
		if err == nil {
			err = transfer(client, "https")
		}
	case "reject-profile":
		err = expectRejected(os.Getenv("REALITY_TEST_PROXY"))
	case "probe":
		err = probe()
	case "reject-bad-uuid":
		err = expectRejected("bad-uuid:7890")
	case "reject-bad-key":
		err = expectRejected("bad-key:7890")
	case "reject-stopped-node":
		err = expectRejected("client:7890")
	default:
		err = fmt.Errorf("unknown fixture command")
	}
	if err != nil {
		if strings.HasPrefix(os.Args[1], "anytls-") || strings.HasPrefix(os.Args[1], "hy-") || strings.HasPrefix(os.Args[1], "transport-") || strings.HasPrefix(os.Args[1], "backup-") || os.Args[1] == "expiry-live" || os.Args[1] == "expiry-persist" || os.Args[1] == "managed-create-failure" || os.Args[1] == "managed-still-failed" || os.Args[1] == "managed-recovered" || os.Args[1] == "managed-configure" || os.Args[1] == "managed-lifecycle" || os.Args[1] == "managed-persist" || os.Args[1] == "telemetry-live" || os.Args[1] == "telemetry-persist" || os.Args[1] == "users-live" || os.Args[1] == "users-persist" || os.Args[1] == "traffic-live" || os.Args[1] == "traffic-persist" {
			fmt.Println("FAIL: " + err.Error())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

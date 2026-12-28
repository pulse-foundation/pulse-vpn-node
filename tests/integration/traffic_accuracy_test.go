//go:build integration

package integration_test

import (
	"strconv"
	"testing"
)

func (l *lab) trafficAccuracy(t *testing.T, protocol string) {
	t.Helper()
	if *trafficProbeFlows == 0 {
		return
	}
	output := l.compose(t, "run", "--rm", "--no-deps", "-T", "-e", "TRAFFIC_PROBE_FLOWS="+strconv.Itoa(*trafficProbeFlows), "probe", "traffic-"+protocol)
	logProbe(t, output)
}

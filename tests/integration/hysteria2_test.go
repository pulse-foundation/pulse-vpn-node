//go:build integration

package integration_test

import (
	"strings"
	"testing"
	"time"
)

func (l *lab) hysteria2(t *testing.T) {
	l.up(t, "node", "client")
	identity := l.coreIdentity(t)
	l.managedProbe(t, "hy-setup", true)
	l.compose(t, "up", "-d", "--no-deps", "--no-build", "--pull", "missing", "--wait", "hy-first", "hy-second", "hy-idle", "hy-other", "hy-db", "hy-wrong", "hy-new", "xhttp-rotated", "xhttp-second")
	hy := l.compose(t, "exec", "-T", "node", "pidof", "hysteria")
	need(t, hy != "", "missing HY2 process")
	l.live(t, "hy-live")
	need(t, l.coreIdentity(t) == identity && l.compose(t, "exec", "-T", "node", "pidof", "hysteria") == hy, "user or transport change restarted a child")
	peaks := l.compose(t, "exec", "-T", "node", "sh", "-c", `for resource in memory pids; do if [ -r /sys/fs/cgroup/$resource.peak ]; then cat /sys/fs/cgroup/$resource.peak; fi; done`)
	if peaks != "" {
		t.Log("HY2 container peaks (memory bytes, PIDs where supported)", peaks)
	}
	l.compose(t, "exec", "-T", "node", "sh", "-c", `kill -KILL "$(pidof hysteria)"`)
	l.compose(t, "restart", "hy-other", "xhttp-second")
	l.managedProbe(t, "hy-persist", false)
	need(t, l.coreIdentity(t) == identity && l.compose(t, "exec", "-T", "node", "pidof", "hysteria") != hy, "failed independent HY2 recovery")
	l.restart(t)
	l.compose(t, "restart", "hy-other", "xhttp-second")
	l.managedProbe(t, "hy-persist", false)
	id := l.compose(t, "ps", "-q", "node")
	agent := l.compose(t, "exec", "-T", "node", "awk", "{print $22}", "/proc/1/stat")
	old := l.coreIdentity(t)
	hy = l.compose(t, "exec", "-T", "node", "pidof", "hysteria")
	l.live(t, "hy-mihomo-crash")
	need(t, l.coreIdentity(t) != old && l.compose(t, "exec", "-T", "node", "pidof", "hysteria") == hy && l.compose(t, "exec", "-T", "node", "awk", "{print $22}", "/proc/1/stat") == agent, "Mihomo recovery replaced agent or HY2")
	l.compose(t, "kill", "-s", "SIGKILL", "node")
	state := l.exited(t, id).State
	need(t, state.ExitCode != 0 && !state.OOMKilled, "agent crash did not terminate the container")
	l.compose(t, "up", "-d", "--no-deps", "--no-build", "--pull", "never", "--wait", "node")
	l.compose(t, "restart", "hy-other", "xhttp-second")
	l.managedProbe(t, "hy-persist", false)
	l.managedProbe(t, "hy-disable", false)
	r := l.run(10*time.Second, l.args("exec", "-T", "node", "pidof", "hysteria")...)
	need(t, r.err != nil && strings.TrimSpace(r.stdout) == "", "HY2 remains after disable")
}

func (l *lab) legacyPort(t *testing.T) {
	l.up(t, "database", "target")
	l.compose(t, "run", "--rm", "--no-deps", "-T", "--entrypoint", "/bin/sh", "configure", "-c", `sed -i 's/"port":8443/"port":19091/' /fixtures/server.json /fixtures/client.json`)
	l.compose(t, "run", "--rm", "--no-deps", "migrate")
	l.compose(t, "up", "--no-deps", "-d", "--wait", "node", "client")
	l.managedProbe(t, "hy-legacy-port", true)
	l.restart(t)
	l.managedProbe(t, "probe", false)
}

func (l *lab) anyTLS(t *testing.T) {
	l.up(t, "node", "client")
	identity := l.coreIdentity(t)
	l.managedProbe(t, "anytls-setup", true)
	l.compose(t, "up", "-d", "--no-deps", "--no-build", "--pull", "missing", "--wait", "second", "any-first", "any-reenabled", "any-new", "any-other", "any-wrong-ca", "any-wrong-ip", "hy-other", "xhttp-rotated")
	hy := l.compose(t, "exec", "-T", "node", "pidof", "hysteria")
	l.managedProbe(t, "anytls-live", false)
	need(t, l.coreIdentity(t) == identity && l.compose(t, "exec", "-T", "node", "pidof", "hysteria") == hy, "TCP changes restarted a child")
	l.compose(t, "restart", "any-new", "any-other")
	l.managedProbe(t, "anytls-persist", false)
	l.crashMihomo(t)
	l.waitReplacement(t, identity)
	need(t, l.compose(t, "exec", "-T", "node", "pidof", "hysteria") == hy, "Mihomo restart affected HY2")
	l.compose(t, "restart", "any-new", "any-other")
	l.managedProbe(t, "anytls-persist", false)
	l.restart(t)
	l.compose(t, "restart", "any-new", "any-other", "hy-other")
	l.managedProbe(t, "anytls-persist", false)
	l.trafficAccuracy(t, "anytls")
}

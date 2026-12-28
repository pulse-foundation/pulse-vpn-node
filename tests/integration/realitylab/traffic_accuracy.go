package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"time"
)

// The target reads an eight-byte length header before the upload payload.
const probeUpload, probeDownload = 4096, 16384

func trafficAccuracy(protocol string) error {
	flows, err := strconv.Atoi(os.Getenv("TRAFFIC_PROBE_FLOWS"))
	if err != nil || flows < 1 || flows > 10000 {
		return errors.New("invalid traffic probe flow count")
	}
	proxy := map[string]string{"raw": "client:7890", "xhttp": "xhttp:7890", "anytls": "any-new:7890"}[protocol]
	before, err := probeSnapshot(protocol, trafficSnapshot{})
	if err != nil {
		return err
	}
	held, err := openTrafficTCP(proxy)
	if err != nil {
		return err
	}
	defer held.conn.Close()
	if err = trafficTCP(held, probeUpload, probeDownload); err != nil {
		return err
	}
	after, err := probeSnapshot(protocol, before)
	if err != nil {
		return err
	}
	if err = trafficDelta(before, after, "local-test", probeUpload+8, probeDownload); err != nil {
		return fmt.Errorf("held connection control: %w", err)
	}
	fmt.Printf("PASS: traffic accuracy %s held upload=%d download=%d bytes fully accounted\n", protocol, probeUpload+8, probeDownload)

	// Start the tail only after the first exchange is durably accounted for.
	start := time.Now()
	if err = trafficTCP(held, probeUpload, probeDownload); err != nil {
		return err
	}
	if err = held.conn.Close(); err != nil {
		return errors.New("cannot close held connection")
	}
	before, err = reportAccuracy(protocol, "tail", 1, time.Since(start), after)
	if err != nil {
		return err
	}
	start = time.Now()
	err = shortExchanges(protocol, flows, func() error {
		session, err := openTrafficTCP(proxy)
		if err != nil {
			return err
		}
		err = trafficTCP(session, probeUpload, probeDownload)
		closeErr := session.conn.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return errors.New("cannot close short connection")
		}
		return nil
	}, os.Stdout)
	if err != nil {
		return err
	}
	_, err = reportAccuracy(protocol, "short", flows, time.Since(start), before)
	return err
}

// Leave room in the live coordinator's 100s watchdog for an exchange and the
// final snapshot. Only completed exchanges can signal progress.
func shortExchanges(protocol string, flows int, exchange func() error, output io.Writer) error {
	const interval = 30 * time.Second
	lastReport := time.Now()
	for completed := 1; completed <= flows; completed++ {
		if err := exchange(); err != nil {
			return err
		}
		if time.Since(lastReport) >= interval {
			if _, err := fmt.Fprintf(output, "PROGRESS: traffic accuracy %s short exchanges=%d/%d\n", protocol, completed, flows); err != nil {
				return errors.New("cannot report traffic probe progress")
			}
			lastReport = time.Now()
		}
	}
	return nil
}

func probeSubtotals(s trafficSnapshot) map[string][2]string {
	if s.Hysteria2ObservedAt == nil || s.Hysteria2ObservedAt.IsZero() {
		return nil
	}
	totals := make(map[string][2]string)
	for _, user := range s.Users {
		if user.Hysteria2 == nil {
			return nil
		}
		totals[user.Name] = [2]string{user.Hysteria2.Upload, user.Hysteria2.Download}
	}
	return totals
}

// The combined observedAt and sequence also advance on HY2-only commits.
// Use the committed Mihomo timestamp solely as a poll marker.
type probeWindow struct {
	before, last trafficSnapshot
	stable       int
	requireHY2   bool
}

func probeObservedAt(s trafficSnapshot) time.Time {
	for _, user := range s.Users {
		if user.Name == "local-test" && user.Live != nil {
			return user.Live.ObservedAt
		}
	}
	return time.Time{}
}

func (w *probeWindow) observe(s trafficSnapshot) (bool, error) {
	if s.State != "collecting" || s.Stale || s.Error != "" {
		return false, nil
	}
	if w.before.AccountingEpoch != "" && (s.AccountingEpoch != w.before.AccountingEpoch || s.ResetCount != w.before.ResetCount) {
		return false, errors.New("traffic continuity lost during probe")
	}
	if w.requireHY2 {
		totals := probeSubtotals(s)
		if totals == nil {
			return false, nil
		}
		if w.before.AccountingEpoch != "" && !maps.Equal(probeSubtotals(w.before), totals) {
			return false, errors.New("Hysteria 2 subtotal changed")
		}
	}
	observed := probeObservedAt(s)
	if !observed.After(probeObservedAt(w.last)) {
		return false, nil
	}
	if w.before.AccountingEpoch == "" {
		w.before = s
	}
	if sameTraffic(w.last, s) {
		w.stable++
	} else {
		w.stable = 1
	}
	w.last = s
	return w.stable >= 3, nil
}

func probeSnapshot(protocol string, before trafficSnapshot) (trafficSnapshot, error) {
	window := probeWindow{before: before, last: before, requireHY2: protocol == "anytls"}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		s, err := trafficRead()
		if err == nil {
			done, err := window.observe(s)
			if done || err != nil {
				return s, err
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return trafficSnapshot{}, errors.New("traffic failed to settle across Mihomo observations")
}

func reportAccuracy(protocol, phase string, flows int, duration time.Duration, before trafficSnapshot) (trafficSnapshot, error) {
	after, err := probeSnapshot(protocol, before)
	if err != nil {
		return after, err
	}
	old, current := trafficTotals(before)["local-test"], trafficTotals(after)["local-test"]
	up, down := current.Upload-old.Upload, current.Download-old.Download
	wantUp, wantDown := uint64(flows*(probeUpload+8)), uint64(flows*probeDownload)
	if up > wantUp || down > wantDown {
		return after, errors.New("traffic probe overcounted or regressed")
	}
	if err = trafficDelta(before, after, "local-test", up, down); err != nil {
		return after, err
	}
	fmt.Printf("PASS: traffic accuracy %s %s exchanges=%d elapsed=%s upload=%d/%d download=%d/%d bytes (accounted/sent)\n",
		protocol, phase, flows, duration.Round(time.Millisecond), up, wantUp, down, wantDown)
	return after, nil
}

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestShortExchangeProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output bytes.Buffer
		failure := errors.New("exchange failed")
		exchanges := 0
		err := shortExchanges("xhttp", 15, func() error {
			exchanges++
			time.Sleep(10 * time.Second)
			if exchanges == 12 {
				return failure
			}
			return nil
		}, &output)
		if !errors.Is(err, failure) || exchanges != 12 {
			t.Fatalf("exchanges=%d, error=%v", exchanges, err)
		}
		const want = "PROGRESS: traffic accuracy xhttp short exchanges=3/15\n" +
			"PROGRESS: traffic accuracy xhttp short exchanges=6/15\n" +
			"PROGRESS: traffic accuracy xhttp short exchanges=9/15\n"
		if output.String() != want {
			t.Fatalf("unexpected progress: %q", output.String())
		}
	})
}

func TestShortExchangesFinishBeforeProgressInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output bytes.Buffer
		err := shortExchanges("xhttp", 10000, func() error { return nil }, &output)
		if err != nil || output.Len() != 0 {
			t.Fatalf("progress=%q, error=%v", output.String(), err)
		}
	})
}

func probeFixture(t *testing.T, poll int64) trafficSnapshot {
	t.Helper()
	var s trafficSnapshot
	if err := json.Unmarshal([]byte(`{
		"state":"collecting","accountingEpoch":"epoch","resetCount":"0",
		"users":[{"name":"local-test","uploadBytes":"0","downloadBytes":"0",
			"live":{},"hysteria2":{"uploadBytes":"0","downloadBytes":"0"}}]
	}`), &s); err != nil {
		t.Fatal(err)
	}
	observed := time.Unix(poll, 0)
	s.ObservedAt, s.Hysteria2ObservedAt = &observed, &observed
	s.Users[0].Live.ObservedAt = observed
	return s
}

func TestProbeWaitsForMihomo(t *testing.T) {
	baseline := probeFixture(t, 1)
	w := probeWindow{requireHY2: true, before: baseline, last: baseline}
	for poll := int64(1); poll <= 4; poll++ {
		for i := 0; i < 10; i++ {
			s := probeFixture(t, poll)
			hy := time.Unix(100*poll+int64(i), 0)
			s.ObservedAt, s.Hysteria2ObservedAt = &hy, &hy
			done, err := w.observe(s)
			if err != nil || done != (poll == 4 && i == 0) {
				t.Fatalf("poll %d HY2 update %d: settled=%v, error=%v", poll, i, done, err)
			}
		}
	}
}

func TestProbeRejectsDiscontinuity(t *testing.T) {
	for _, change := range []func(*trafficSnapshot){
		func(s *trafficSnapshot) { s.AccountingEpoch = "new" },
		func(s *trafficSnapshot) { s.ResetCount = "1" },
		func(s *trafficSnapshot) { s.Users[0].Hysteria2.Upload = "4104" },
	} {
		baseline := probeFixture(t, 1)
		w := probeWindow{requireHY2: true, before: baseline, last: baseline}
		s := probeFixture(t, 2)
		s.Users[0].Upload = "4104"
		change(&s)
		if _, err := w.observe(s); err == nil {
			t.Fatal("accepted discontinuous control observation")
		}
	}
}

func TestProbeRequiresBothSourcesAndStableTotals(t *testing.T) {
	baseline := probeFixture(t, 1)
	w := probeWindow{requireHY2: true, before: baseline, last: baseline}
	for poll := int64(2); poll <= 7; poll++ {
		s := probeFixture(t, poll)
		switch poll {
		case 2:
			s.Users[0].Live = nil
		case 3:
			s.Hysteria2ObservedAt = nil
		case 4:
			s.Users[0].Hysteria2 = nil
		default:
			s.Users[0].Upload = "4104"
		}
		done, err := w.observe(s)
		if err != nil || done != (poll == 7) {
			t.Fatalf("poll %d: settled=%v, error=%v", poll, done, err)
		}
	}
}

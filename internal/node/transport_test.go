package node

import "testing"

func TestTransportSettings(t *testing.T) {
	for _, input := range []TransportInput{
		{},
		{Type: "raw", Mode: "auto"},
		{Type: "raw", Path: "/test/"},
		{Type: "xhttp", Mode: "auto"},
		{Type: "xhttp", Mode: "packet-up", Path: "/test/"},
		{Type: "xhttp", Mode: "auto", Path: "//"},
		{Type: "xhttp", Mode: "auto", Path: "/../"},
		{Type: "xhttp", Mode: "auto", Path: "/test"},
	} {
		if _, err := input.Settings(); err != ErrInvalid {
			t.Fatal("invalid transport accepted")
		}
	}
	v := validVLESS()
	v.Transport = ConnectionTransport{Type: "xhttp", Mode: "auto", Path: "/test/", Flow: VisionFlow}
	if v.Validate() == nil {
		t.Fatal("XHTTP accepted Vision")
	}
	v.Transport = ConnectionTransport{Type: "raw"}
	if v.Validate() == nil {
		t.Fatal("stored RAW lost Vision")
	}
}

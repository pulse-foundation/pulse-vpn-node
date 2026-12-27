package node

import "testing"

func TestXHTTPRequiresIndependentReality(t *testing.T) {
	raw := validVLESS()
	change := XHTTPChange{Enabled: true, ListenPort: 8444, Transport: XHTTPTransport{Type: XHTTPID, Mode: "auto", Path: "/test/"}}
	for _, tc := range []struct {
		name   string
		mutate func(*XHTTP)
	}{
		{"wrong ID", func(x *XHTTP) { x.ID = "raw" }},
		{"shared private key", func(x *XHTTP) { x.Reality.PrivateKey = raw.Reality.PrivateKey }},
		{"shared short ID", func(x *XHTTP) { x.Reality.ShortIDs = raw.Reality.ShortIDs }},
		{"different target", func(x *XHTTP) { x.Reality.Destination = "other.test:443" }},
		{"different SNI", func(x *XHTTP) { x.Reality.ServerNames = []string{"other.test"} }},
		{"invalid path", func(x *XHTTP) { x.Transport.Path = "//" }},
		{"port overlap", func(x *XHTTP) { x.ListenPort = raw.Port }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := change.Settings(&raw)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(v.XHTTP)
			if v.Validate() == nil {
				t.Fatal("accepted invalid endpoint")
			}
		})
	}
}

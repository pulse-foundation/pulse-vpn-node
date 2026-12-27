package node

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"time"
)

// A node keeps one trust anchor across disable, restore and leaf renewal.
// Only this anchor and the IP are exposed to clients.
func NewHysteria2Settings(ip string, now time.Time) (*Hysteria2Settings, error) {
	tls, err := NewIPTLS(ip, now)
	if err != nil {
		return nil, err
	}
	return &Hysteria2Settings{Enabled: true, IP: tls.IP, CACertificate: tls.CACertificate, CAPrivateKey: tls.CAPrivateKey}, nil
}

type IPTLS struct {
	IP            string `json:"ip"`
	CACertificate string `json:"caCertificate"`
	CAPrivateKey  string `json:"caPrivateKey"`
}

func NewIPTLS(ip string, now time.Time) (*IPTLS, error) {
	if !ValidIP(ip) {
		return nil, ErrInvalid
	}
	ca := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "Pulse VPN Node"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
		BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	cert, key, err := issueCertificate(ca, ca, nil)
	if err != nil {
		return nil, err
	}
	return &IPTLS{IP: ip, CACertificate: cert, CAPrivateKey: key}, nil
}

func issueCertificate(template, parent *x509.Certificate, signer *ecdsa.PrivateKey) (string, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", ErrUnavailable
	}
	if signer == nil {
		signer = key
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return "", "", ErrUnavailable
	}
	template.SerialNumber = serial
	cert, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		return "", "", ErrUnavailable
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", ErrUnavailable
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})), nil
}

func (s IPTLS) authority() (*x509.Certificate, *ecdsa.PrivateKey, error) {
	pair, err := tls.X509KeyPair([]byte(s.CACertificate), []byte(s.CAPrivateKey))
	if err != nil || len(pair.Certificate) != 1 || !ValidIP(s.IP) {
		return nil, nil, ErrInvalid
	}
	ca := pair.Leaf
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() || !ca.IsCA || !ca.MaxPathLenZero || ca.KeyUsage != x509.KeyUsageCertSign || ca.CheckSignatureFrom(ca) != nil || string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})) != s.CACertificate {
		return nil, nil, ErrInvalid
	}
	return ca, key, nil
}

func (s IPTLS) validAuthority() bool {
	_, _, err := s.authority()
	return err == nil
}

func (s IPTLS) Validate(now time.Time) error {
	ca, _, err := s.authority()
	if err != nil || now.Before(ca.NotBefore) || !now.Before(ca.NotAfter) {
		return ErrInvalid
	}
	return nil
}

// IssueLeaf returns a PEM leaf, its CA and the leaf private key in that order.
func (s IPTLS) IssueLeaf(now time.Time) ([]byte, time.Time, error) {
	ca, key, err := s.authority()
	if err != nil || now.Before(ca.NotBefore) || !now.Before(ca.NotAfter) {
		return nil, time.Time{}, ErrInvalid
	}
	expiry := now.AddDate(1, 0, 0)
	if expiry.After(ca.NotAfter) {
		expiry = ca.NotAfter
	}
	leaf := &x509.Certificate{
		IPAddresses: []net.IP{net.ParseIP(s.IP)},
		NotBefore:   now.Add(-time.Hour), NotAfter: expiry,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, private, err := issueCertificate(leaf, ca, key)
	if err != nil {
		return nil, time.Time{}, err
	}
	return []byte(cert + s.CACertificate + private), expiry, nil
}

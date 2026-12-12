package ops

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDiagnosticsTLSVerification(t *testing.T) {
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey, leafKey := key(), key()
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Diagnostics CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	const day = 24 * time.Hour
	for _, tc := range []struct {
		name, host, status     string
		remaining              time.Duration
		self, trusted, matches bool
	}{
		{"self signed", "mx.test", "error", 30 * day, true, false, true},
		{"wrong host", "wrong.test", "error", 30 * day, false, true, false},
		{"expired", "mx.test", "error", -time.Minute, false, false, true},
		{"near expiry", "mx.test", "warn", 14 * day, false, true, true},
		{"valid", "mx.test", "ok", 14*day + time.Hour, false, true, true},
		{"SAN only", "mx.test", "ok", 30 * day, false, true, true},
		{"IP SAN", "127.0.0.1", "ok", 30 * day, false, true, true},
		{"SAN overrides CN", "mx.test", "ok", 30 * day, false, true, true},
		{"CN alone matches", "other.test", "error", 30 * day, false, true, false},
		{"missing intermediate", "mx.test", "error", 30 * day, false, false, true},
		{"STARTTLS 25", "mx.test", "ok", 30 * day, false, true, true},
		{"STARTTLS 587", "wrong.test", "error", 30 * day, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "mx.test"}, DNSNames: []string{"mx.test"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(tc.remaining), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
			issuer, signer := ca, caKey
			switch tc.name {
			case "SAN only":
				leaf.Subject = pkix.Name{}
			case "IP SAN":
				leaf.Subject = pkix.Name{}
				leaf.DNSNames = nil
				leaf.IPAddresses = []net.IP{net.ParseIP(tc.host)}
			case "SAN overrides CN", "CN alone matches":
				leaf.Subject.CommonName = "other.test"
			case "missing intermediate":
				signer = key()
				intermediate := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "Intermediate"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter}
				der, err := x509.CreateCertificate(rand.Reader, intermediate, ca, &signer.PublicKey, caKey)
				if err != nil {
					t.Fatal(err)
				}
				issuer, err = x509.ParseCertificate(der)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.self {
				issuer, signer = leaf, leafKey
			}
			der, err := x509.CreateCertificate(rand.Reader, leaf, issuer, &leafKey.PublicKey, signer)
			if err != nil {
				t.Fatal(err)
			}
			cfg := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: leafKey}}}
			var addr *net.TCPAddr
			startTLS := strings.HasPrefix(tc.name, "STARTTLS")
			if startTLS {
				addr = mockSMTPStartTLS(t, cfg)
			} else {
				srv := httptest.NewUnstartedServer(nil)
				srv.TLS = cfg
				srv.StartTLS()
				defer srv.Close()
				addr = srv.Listener.Addr().(*net.TCPAddr)
			}
			got := probeTLS(t.Context(), tc.name, addr.IP.String(), addr.Port, tc.host, startTLS, roots)
			if got.Status != tc.status || got.Subject != leaf.Subject.CommonName || got.HostnameMatches != tc.matches || got.ChainTrusted != tc.trusted || got.Detail == "" || tc.matches && !slices.Contains(got.SANs, tc.host) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// Exercise the SMTP greeting, upgrade and second EHLO on an ephemeral port.
func mockSMTPStartTLS(t *testing.T, cfg *tls.Config) *net.TCPAddr {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { ln.Close(); <-done })
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprint(conn, "220 mx.test ESMTP\r\n")
		reader := bufio.NewReader(conn)
		if line, _ := reader.ReadString('\n'); !strings.HasPrefix(line, "EHLO ") {
			return
		}
		fmt.Fprint(conn, "250-mx.test\r\n250 STARTTLS\r\n")
		if line, _ := reader.ReadString('\n'); line != "STARTTLS\r\n" {
			return
		}
		fmt.Fprint(conn, "220 Ready\r\n")
		secure := tls.Server(conn, cfg)
		if line, _ := bufio.NewReader(secure).ReadString('\n'); strings.HasPrefix(line, "EHLO ") {
			fmt.Fprint(secure, "250 mx.test\r\n")
		}
	}()
	return ln.Addr().(*net.TCPAddr)
}

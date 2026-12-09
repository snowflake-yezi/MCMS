package domain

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
	"slices"
	"strings"
	"testing"
	"time"
)

func probeCertificate(t *testing.T, now time.Time, san string, days int, selfSigned bool) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey, leafKey := key(), key()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Probe CA"}, NotBefore: now.AddDate(-1, 0, 0), NotAfter: now.AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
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
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "SMTP"}, DNSNames: []string{san, strings.ToUpper(san)}, NotBefore: now.AddDate(0, 0, -7), NotAfter: now.AddDate(0, 0, days), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if selfSigned {
		ca, caKey = leaf, leafKey
	}
	der, err = x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey}, roots
}

// Serve the SMTP greeting and both EHLO exchanges on the same connection.
func smtpProbeServer(t *testing.T, cert tls.Certificate, startTLS bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { ln.Close(); <-done })
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		reader := bufio.NewReader(c)
		fmt.Fprint(c, "220 ready\r\n")
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			switch strings.TrimSpace(line) {
			case "EHLO mcms.local":
				if startTLS {
					fmt.Fprint(c, "250-probe\r\n250 STARTTLS\r\n")
				} else {
					fmt.Fprint(c, "250 probe\r\n")
				}
			case "STARTTLS":
				fmt.Fprint(c, "220 begin TLS\r\n")
				c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				reader = bufio.NewReader(c)
				startTLS = false
			case "QUIT":
				fmt.Fprint(c, "221 bye\r\n")
				return
			default:
				fmt.Fprint(c, "500 unexpected\r\n")
			}
		}
	}()
	return ln.Addr().String()
}

func TestProbeMXTLS(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	const host = "mx.example.test"
	for _, tc := range []struct {
		status, san string
		days        int
	}{{"ok", host, 60}, {"expiring", host, 7}, {"mismatch", "other.example.test", 60}, {"expired", host, -1}, {"untrusted", host, 60}, {"no_starttls", host, 60}} {
		t.Run(tc.status, func(t *testing.T) {
			cert, roots := probeCertificate(t, now, tc.san, tc.days, tc.status == "untrusted")
			supported := tc.status != "no_starttls"
			r := ProbeMXTLS(t.Context(), smtpProbeServer(t, cert, supported), host, roots, now)
			if r.Status != tc.status || r.ValidForMX != (tc.status == "ok" || tc.status == "expiring") || r.StartTLSSupported != supported || r.DNSNames == nil {
				t.Fatalf("unexpected report: %+v", r)
			}
			if supported && (r.HostnameMatches != (tc.san == host) || r.ChainTrusted != (tc.status != "untrusted" && tc.status != "expired") || !slices.Equal(r.DNSNames, []string{tc.san}) || r.DaysRemaining == nil || *r.DaysRemaining != tc.days) {
				t.Fatalf("unexpected certificate: %+v", r)
			}
		})
	}
	for _, host := range []string{host, "bad host!"} {
		r := ProbeMXTLS(t.Context(), "", host, nil, now)
		if r.Status != "error" || r.ProbeSource != "none" || r.Error == "" {
			t.Fatal(r)
		}
	}
}

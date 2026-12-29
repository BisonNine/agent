/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package tlscert

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.bison9.com/agent/clock"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// stubHost replaces the host lookups for the test.
func stubHost(t *testing.T, host, cname string, addrs []net.Addr) {
	t.Helper()
	oldHost, oldAddrs, oldCNAME := hostname, interfaceAddrs, lookupCNAME
	t.Cleanup(func() { hostname, interfaceAddrs, lookupCNAME = oldHost, oldAddrs, oldCNAME })
	hostname = func() (string, error) { return host, nil }
	interfaceAddrs = func() ([]net.Addr, error) { return addrs, nil }
	lookupCNAME = func(context.Context, string) (string, error) {
		if cname == "" {
			return "", errors.New("no such host")
		}
		return cname, nil
	}
}

func ipNet(s string) net.Addr { return &net.IPNet{IP: net.ParseIP(s), Mask: net.CIDRMask(24, 32)} }

// writeSelfSigned writes a pair this package would have generated.
func writeSelfSigned(t *testing.T, certPath, keyPath string, names []string, now time.Time) {
	t.Helper()
	certPEM, keyPEM, err := newSelfSigned(names, now)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, certPath, certPEM)
	writeFile(t, keyPath, keyPEM)
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeCASigned writes a leaf signed by a fresh CA, as an operator's
// certificate would be.
func writeCASigned(t *testing.T, certPath, keyPath string, notBefore, notAfter time.Time, names ...string) {
	t.Helper()
	writeCASignedOrg(t, certPath, keyPath, nil, notBefore, notAfter, names...)
}

// writeCASignedOrg is writeCASigned with the leaf's Subject Organization.
func writeCASignedOrg(t *testing.T, certPath, keyPath string, org []string, notBefore, notAfter time.Time, names ...string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test CA"},
		NotBefore:             notBefore,
		NotAfter:              notAfter.AddDate(1, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: names[0], Organization: org},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	writeFile(t, keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

// writeOperatorSelfSigned writes a self-signed pair without the package's
// mark, as `openssl req -x509` would.
func writeOperatorSelfSigned(t *testing.T, certPath, keyPath string, notBefore, notAfter time.Time, names ...string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(7),
		Subject:               pkix.Name{CommonName: names[0], Organization: []string{"Example Operations"}},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              names,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	writeFile(t, keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

// dirEntries lists the names in dir, to catch stray temporary files.
func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

func readBoth(t *testing.T, dir string) []byte {
	t.Helper()
	var out []byte
	for _, name := range []string{DefaultCertName, DefaultKeyName} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, data...)
	}
	return out
}

func mustLoad(t *testing.T, opts Options) *Certificate {
	t.Helper()
	c, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoadOrder(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	base := t.TempDir()
	fileCert, fileKey := filepath.Join(base, "file", "c.pem"), filepath.Join(base, "file", "k.pem")
	envCert, envKey := filepath.Join(base, "env", "c.pem"), filepath.Join(base, "env", "k.pem")
	dir := filepath.Join(base, "dir")
	writeCASigned(t, fileCert, fileKey, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "file.example")
	writeCASigned(t, envCert, envKey, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "env.example")
	writeCASigned(t, filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName), t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "dir.example")
	t.Setenv("TLSCERT_TEST_CERT", envCert)
	t.Setenv("TLSCERT_TEST_KEY", envKey)

	opts := Options{CertFile: fileCert, KeyFile: fileKey, EnvCert: "TLSCERT_TEST_CERT", EnvKey: "TLSCERT_TEST_KEY", Dir: dir, Clock: clk}
	if info := mustLoad(t, opts).Info(); info.Source != SourceFile || info.CertFile != fileCert || info.DNSNames[0] != "file.example" {
		t.Errorf("explicit paths: got %+v", info)
	}
	opts.CertFile, opts.KeyFile = "", ""
	if info := mustLoad(t, opts).Info(); info.Source != SourceEnv || info.KeyFile != envKey || info.DNSNames[0] != "env.example" {
		t.Errorf("env: got %+v", info)
	}
	t.Setenv("TLSCERT_TEST_CERT", "")
	t.Setenv("TLSCERT_TEST_KEY", "")
	if info := mustLoad(t, opts).Info(); info.Source != SourceDir || info.DNSNames[0] != "dir.example" {
		t.Errorf("dir: got %+v", info)
	}
}

func TestHalfPairAndIncomplete(t *testing.T) {
	stubHost(t, "alice", "", nil)
	t.Setenv("TLSCERT_TEST_CERT", "/x/cert.pem")
	t.Setenv("TLSCERT_TEST_KEY", "")
	for name, opts := range map[string]Options{
		"cert file only": {CertFile: "/x/cert.pem"},
		"key file only":  {KeyFile: "/x/key.pem"},
		"env name only":  {EnvCert: "TLSCERT_TEST_CERT"},
		"env value only": {EnvCert: "TLSCERT_TEST_CERT", EnvKey: "TLSCERT_TEST_KEY"},
	} {
		if _, err := Load(opts); !errors.Is(err, ErrHalfPair) {
			t.Errorf("%s: err = %v, want ErrHalfPair", name, err)
		}
	}
	if _, err := Load(Options{}); err == nil {
		t.Error("empty options: no error")
	}
}

func TestRequireFilesMissing(t *testing.T) {
	stubHost(t, "alice", "", nil)
	dir := filepath.Join(t.TempDir(), "tls")
	_, err := Load(Options{Dir: dir})
	if !errors.Is(err, ErrMissing) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want ErrMissing and fs.ErrNotExist", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dir was created: %v", err)
	}
}

func TestExplicitPathsNeverWritten(t *testing.T) {
	stubHost(t, "alice", "", nil)
	base := t.TempDir()
	cert, key := filepath.Join(base, "c.pem"), filepath.Join(base, "k.pem")
	_, err := Load(Options{CertFile: cert, KeyFile: key, Dir: base, Missing: SelfSignedIfMissing})
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("err = %v, want ErrMissing", err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("files written: %v", entries)
	}
}

func TestEnvPathsNeverWritten(t *testing.T) {
	stubHost(t, "alice", "", nil)
	base := t.TempDir()
	t.Setenv("TLSCERT_TEST_CERT", filepath.Join(base, "c.pem"))
	t.Setenv("TLSCERT_TEST_KEY", filepath.Join(base, "k.pem"))
	_, err := Load(Options{EnvCert: "TLSCERT_TEST_CERT", EnvKey: "TLSCERT_TEST_KEY", Dir: base, Missing: SelfSignedIfMissing})
	if !errors.Is(err, ErrMissing) {
		t.Fatalf("err = %v, want ErrMissing", err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("files written: %v", entries)
	}
}

func TestGeneratedPairNeedsTwoNames(t *testing.T) {
	stubHost(t, "alice", "", nil)
	dir := t.TempDir()
	if _, err := Load(Options{Dir: dir, CertName: "both.pem", KeyName: "both.pem", Missing: SelfSignedIfMissing}); err == nil {
		t.Error("one file for a generated pair accepted")
	}
}

func TestGenerateSelfSigned(t *testing.T) {
	stubHost(t, "Alice", "alice.example.com.", []net.Addr{
		ipNet("127.0.0.1"), ipNet("169.254.1.1"), ipNet("192.0.2.10"),
		&net.IPAddr{IP: net.ParseIP("2001:db8::1")}, &net.IPAddr{IP: net.ParseIP("fe80::1")},
	})
	clk := clock.NewFake(t0)
	dir := filepath.Join(t.TempDir(), "tls")
	c := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Names: []string{"Bob.Example", "[2001:DB8::2]"}, Clock: clk})
	info := c.Info()
	if info.Source != SourceGenerated || !info.Generated || info.Reason != "missing" || !info.SelfSigned {
		t.Errorf("info = %+v", info)
	}
	wantDNS := []string{"alice", "alice.example.com", "bob.example", "localhost"}
	wantIPs := []string{"192.0.2.10", "2001:db8::1", "2001:db8::2", "127.0.0.1", "::1"}
	if !slices.Equal(info.DNSNames, wantDNS) || !slices.Equal(info.IPAddresses, wantIPs) {
		t.Errorf("names = %v %v, want %v %v", info.DNSNames, info.IPAddresses, wantDNS, wantIPs)
	}
	if info.Subject != "CN=alice,O="+Mark {
		t.Errorf("subject = %q", info.Subject)
	}
	if !info.NotBefore.Equal(t0.Add(-5*time.Minute)) || !info.NotAfter.Equal(t0.AddDate(10, 0, 0)) {
		t.Errorf("validity = %s to %s, want ten years from %s", info.NotBefore, info.NotAfter, t0)
	}
	certs := c.TLSConfig().Certificates
	if certs != nil {
		t.Error("TLSConfig sets Certificates; want GetCertificate only")
	}
	pair, err := c.TLSConfig().GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := pair.PrivateKey.(*ecdsa.PrivateKey); !ok || k.Curve != elliptic.P256() {
		t.Errorf("key is %T, want ECDSA P-256", pair.PrivateKey)
	}
	if pair.Leaf.IsCA || !slices.Equal(pair.Leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Errorf("leaf IsCA=%v EKU=%v", pair.Leaf.IsCA, pair.Leaf.ExtKeyUsage)
	}

	again := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Names: []string{"bob.example", "2001:db8::2"}, Clock: clk}).Info()
	if again.Generated || again.Fingerprint != info.Fingerprint || again.Source != SourceGenerated {
		t.Errorf("second load regenerated or changed source: %+v", again)
	}
}

func TestOperatorPairInDirNeverReplaced(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	opts := func(dir string) Options {
		return Options{Dir: dir, Missing: SelfSignedIfMissing, Names: []string{"not-covered.example"}, Clock: clk}
	}
	pairIn := func(dir string) (string, string) {
		return filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)
	}

	t.Run("valid but not covering the names", func(t *testing.T) {
		dir := t.TempDir()
		cert, key := pairIn(dir)
		writeCASigned(t, cert, key, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "op.example")
		before := readBoth(t, dir)
		c := mustLoad(t, opts(dir))
		if info := c.Info(); info.Source != SourceDir || info.Generated || info.SelfSigned {
			t.Errorf("info = %+v", info)
		}
		if changed, err := c.Reload(); changed || err != nil {
			t.Errorf("Reload = %v, %v", changed, err)
		}
		if err := c.Regenerate(); !errors.Is(err, ErrNotGenerated) {
			t.Errorf("Regenerate err = %v, want ErrNotGenerated", err)
		}
		if !bytes.Equal(before, readBoth(t, dir)) {
			t.Error("operator pair was rewritten")
		}
	})
	t.Run("expiring", func(t *testing.T) {
		dir := t.TempDir()
		cert, key := pairIn(dir)
		writeCASigned(t, cert, key, t0.Add(-time.Hour), t0.Add(24*time.Hour), "op.example")
		before := readBoth(t, dir)
		if info := mustLoad(t, opts(dir)).Info(); info.Source != SourceDir || info.Generated {
			t.Errorf("info = %+v", info)
		}
		if !bytes.Equal(before, readBoth(t, dir)) {
			t.Error("operator pair was rewritten")
		}
	})
	t.Run("expired", func(t *testing.T) {
		dir := t.TempDir()
		cert, key := pairIn(dir)
		writeCASigned(t, cert, key, t0.AddDate(-1, 0, 0), t0.Add(-time.Hour), "op.example")
		before := readBoth(t, dir)
		if _, err := Load(opts(dir)); !errors.Is(err, ErrExpired) {
			t.Errorf("err = %v, want ErrExpired", err)
		}
		if !bytes.Equal(before, readBoth(t, dir)) {
			t.Error("operator pair was rewritten")
		}
	})
	t.Run("key does not match", func(t *testing.T) {
		dir := t.TempDir()
		cert, key := pairIn(dir)
		writeCASigned(t, cert, key, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "op.example")
		other := t.TempDir()
		otherCert, otherKey := pairIn(other)
		writeCASigned(t, otherCert, otherKey, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "other.example")
		data, err := os.ReadFile(otherKey)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, key, data)
		before := readBoth(t, dir)
		if _, err := Load(opts(dir)); err == nil {
			t.Error("mismatched pair loaded")
		}
		if !bytes.Equal(before, readBoth(t, dir)) {
			t.Error("operator pair was rewritten")
		}
	})
	t.Run("certificate unparseable", func(t *testing.T) {
		dir := t.TempDir()
		cert, key := pairIn(dir)
		writeFile(t, cert, []byte("not a certificate"))
		writeFile(t, key, []byte("not a key"))
		if _, err := Load(opts(dir)); err == nil {
			t.Error("garbage loaded")
		}
		if got, err := os.ReadFile(cert); err != nil || string(got) != "not a certificate" {
			t.Error("certificate was rewritten")
		}
	})
	t.Run("operator key beside an operator self-signed certificate", func(t *testing.T) {
		// Neither file is touched, even when the certificate is expiring.
		for name, notAfter := range map[string]time.Time{"valid": t0.AddDate(1, 0, 0), "expiring": t0.Add(24 * time.Hour)} {
			dir := t.TempDir()
			cert, key := pairIn(dir)
			writeOperatorSelfSigned(t, cert, key, t0.Add(-time.Hour), notAfter, "op.example")
			other := t.TempDir()
			otherCert, otherKey := pairIn(other)
			writeOperatorSelfSigned(t, otherCert, otherKey, t0.Add(-time.Hour), notAfter, "op.example")
			data, err := os.ReadFile(otherKey)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, key, data)
			before := readBoth(t, dir)
			if _, err := Load(opts(dir)); err == nil {
				t.Errorf("%s: mismatched pair loaded", name)
			}
			if !bytes.Equal(before, readBoth(t, dir)) {
				t.Errorf("%s: the operator's key was rewritten", name)
			}
		}
	})
	t.Run("key without certificate", func(t *testing.T) {
		dir := t.TempDir()
		_, key := pairIn(dir)
		writeFile(t, key, []byte("operator key"))
		if _, err := Load(opts(dir)); !errors.Is(err, ErrMissing) {
			t.Errorf("err = %v, want ErrMissing", err)
		}
		if got, err := os.ReadFile(key); err != nil || string(got) != "operator key" {
			t.Error("key was rewritten")
		}
	})
}

// The expected names for host "alice" with no interfaces and no CNAME.
var aliceNames = []string{"alice", "localhost", "127.0.0.1", "::1"}

func TestOperatorSelfSignedPairNeverWritten(t *testing.T) {
	stubHost(t, "alice", "", nil)
	for _, tc := range []struct {
		name                string
		notBefore, notAfter time.Time
		names               []string
		wantErr             error // nil: loaded as the operator's pair
	}{
		{"valid", t0.Add(-time.Hour), t0.AddDate(1, 0, 0), aliceNames, nil},
		{"expiring", t0.Add(-time.Hour), t0.Add(24 * time.Hour), aliceNames, nil},
		{"expired", t0.AddDate(-1, 0, 0), t0.Add(-time.Hour), aliceNames, ErrExpired},
		{"not yet valid", t0.Add(time.Hour), t0.AddDate(1, 0, 0), aliceNames, ErrNotYet},
		{"names do not match", t0.Add(-time.Hour), t0.AddDate(1, 0, 0), []string{"canban.example"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := clock.NewFake(t0)
			dir := t.TempDir()
			writeOperatorSelfSigned(t, filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName), tc.notBefore, tc.notAfter, tc.names...)
			before := readBoth(t, dir)
			opts := Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clk}
			c, err := Load(opts)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("err = %v, want %v", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if info := c.Info(); info.Source != SourceDir || info.Generated || !info.SelfSigned {
					t.Errorf("info = %+v", info)
				}
				if changed, err := c.Reload(); changed || err != nil {
					t.Errorf("Reload = %v, %v", changed, err)
				}
				if err := c.Regenerate(); !errors.Is(err, ErrNotGenerated) {
					t.Errorf("Regenerate err = %v, want ErrNotGenerated", err)
				}
				clk.Set(tc.notAfter.Add(-time.Hour))
				if _, err := c.Reload(); err != nil {
					t.Errorf("Reload near expiry: %v", err)
				}
				clk.Set(tc.notAfter.Add(time.Hour))
				if _, err := c.Reload(); !errors.Is(err, ErrExpired) {
					t.Errorf("Reload after expiry err = %v, want ErrExpired", err)
				}
			}
			if !bytes.Equal(before, readBoth(t, dir)) {
				t.Error("the operator's self-signed pair was rewritten")
			}
			if got := dirEntries(t, dir); !slices.Equal(got, []string{DefaultCertName, DefaultKeyName}) {
				t.Errorf("Dir holds %v", got)
			}
		})
	}
}

func TestMarkedPairRenewed(t *testing.T) {
	stubHost(t, "alice", "", nil)
	for _, tc := range []struct {
		name       string
		notBefore  time.Time
		names      []string
		wantReason string
	}{
		{"expiring", t0.AddDate(-10, 0, 1), aliceNames, "expiring"},
		{"expired", t0.AddDate(-11, 0, 0), aliceNames, "expiring"},
		{"not yet valid", t0.Add(time.Hour), aliceNames, "unloadable: "},
		{"names do not match", t0, []string{"canban.example"}, "names changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSelfSigned(t, filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName), tc.names, tc.notBefore)
			before := readBoth(t, dir)
			info := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)}).Info()
			if !info.Generated || info.Source != SourceGenerated || !strings.HasPrefix(info.Reason, tc.wantReason) {
				t.Errorf("info = %+v, want reason %q", info, tc.wantReason)
			}
			if bytes.Equal(before, readBoth(t, dir)) {
				t.Error("the marked pair was not renewed")
			}
		})
	}
}

// A generated pair whose key was not written (the old failure: a new
// certificate beside the previous key, which matches neither) is regenerated.
func TestMarkedPairWithBadKeyRecovers(t *testing.T) {
	stubHost(t, "alice", "", nil)
	for name, key := range map[string]func(t *testing.T) []byte{
		"previous generated key": func(t *testing.T) []byte {
			t.Helper()
			old := t.TempDir()
			writeSelfSigned(t, filepath.Join(old, DefaultCertName), filepath.Join(old, DefaultKeyName), aliceNames, t0)
			data, err := os.ReadFile(filepath.Join(old, DefaultKeyName))
			if err != nil {
				t.Fatal(err)
			}
			return data
		},
		"unparseable key": func(*testing.T) []byte { return []byte("not a key") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			certPath, keyPath := filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)
			writeSelfSigned(t, certPath, keyPath, aliceNames, t0)
			writeFile(t, keyPath, key(t))
			c, err := Load(Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if info := c.Info(); !info.Generated || !strings.HasPrefix(info.Reason, "unloadable: ") {
				t.Errorf("info = %+v", info)
			}
			if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
				t.Errorf("the pair on disk does not load: %v", err)
			}
			if got := dirEntries(t, dir); !slices.Equal(got, []string{DefaultCertName, DefaultKeyName}) {
				t.Errorf("Dir holds %v", got)
			}
		})
	}
}

func TestRegenerateExpiringAndChanged(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "self-signed.crt"), filepath.Join(dir, "self-signed.key")
	opts := Options{Dir: dir, CertName: "self-signed.crt", KeyName: "self-signed.key", Missing: SelfSignedIfMissing, Names: []string{"a.example"}, Clock: clk}
	first := mustLoad(t, opts).Info()
	if first.CertFile != cert || first.KeyFile != key {
		t.Fatalf("paths = %s %s", first.CertFile, first.KeyFile)
	}

	opts.Names = []string{"b.example"}
	changed := mustLoad(t, opts).Info()
	if !changed.Generated || changed.Reason != "names changed" || !slices.Contains(changed.DNSNames, "b.example") {
		t.Errorf("names: %+v", changed)
	}

	stubHost(t, "bob", "", nil)
	if info := mustLoad(t, opts).Info(); info.Reason != "names changed" || !slices.Contains(info.DNSNames, "bob") {
		t.Errorf("hostname change: %+v", info)
	}

	clk.Set(t0.AddDate(10, 0, 0).Add(-29 * 24 * time.Hour))
	expiring := mustLoad(t, opts).Info()
	if expiring.Reason != "expiring" || !expiring.NotAfter.After(clk.Now().AddDate(9, 0, 0)) {
		t.Errorf("expiring: %+v", expiring)
	}

	clk.Set(expiring.NotAfter.Add(time.Hour))
	if info := mustLoad(t, opts).Info(); info.Reason != "expiring" {
		t.Errorf("expired: %+v", info)
	}

	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if info := mustLoad(t, opts).Info(); !info.Generated || len(info.Reason) < len("unloadable: ") || info.Reason[:len("unloadable: ")] != "unloadable: " {
		t.Errorf("unloadable: %+v", info)
	}
}

func TestReloadFilePair(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	base := t.TempDir()
	cert, key := filepath.Join(base, "c.pem"), filepath.Join(base, "k.pem")
	writeCASigned(t, cert, key, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "one.example")
	c := mustLoad(t, Options{CertFile: cert, KeyFile: key, Clock: clk})
	cfg := c.TLSConfig()
	first := c.Info().Fingerprint

	if changed, err := c.Reload(); changed || err != nil {
		t.Errorf("unchanged Reload = %v, %v", changed, err)
	}

	writeCASigned(t, cert, key, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "two.example-longer-name")
	if changed, err := c.Reload(); !changed || err != nil {
		t.Fatalf("Reload = %v, %v", changed, err)
	}
	second := c.Info()
	if second.Fingerprint == first || second.DNSNames[0] != "two.example-longer-name" || second.Source != SourceFile {
		t.Errorf("after reload: %+v", second)
	}
	served, err := cfg.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if Fingerprint(served.Leaf) != second.Fingerprint {
		t.Error("an earlier TLSConfig does not serve the reloaded pair")
	}

	writeFile(t, key, []byte("broken key, of a different size"))
	if changed, err := c.Reload(); changed || err == nil {
		t.Errorf("bad pair Reload = %v, %v", changed, err)
	}
	if c.Info().Fingerprint != second.Fingerprint {
		t.Error("bad pair replaced the served one")
	}
	if err := os.Remove(cert); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reload(); !errors.Is(err, ErrMissing) {
		t.Errorf("missing file Reload err = %v", err)
	}
}

func TestReloadSymlinkTarget(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	base := t.TempDir()
	for _, v := range []string{"v1", "v2"} {
		writeCASigned(t, filepath.Join(base, v, "c.pem"), filepath.Join(base, v, "k.pem"), t0.Add(-time.Hour), t0.AddDate(1, 0, 0), v+".example")
	}
	live := filepath.Join(base, "live")
	if err := os.Symlink(filepath.Join(base, "v1"), live); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	c := mustLoad(t, Options{CertFile: filepath.Join(live, "c.pem"), KeyFile: filepath.Join(live, "k.pem"), Clock: clk})
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "v2"), live); err != nil {
		t.Fatal(err)
	}
	if changed, err := c.Reload(); !changed || err != nil {
		t.Fatalf("Reload = %v, %v", changed, err)
	}
	if got := c.Info().DNSNames[0]; got != "v2.example" {
		t.Errorf("serving %s, want v2.example", got)
	}
}

func TestReloadGeneratedAndSetNames(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	dir := t.TempDir()
	c := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clk})
	first := c.Info().Fingerprint

	if changed, err := c.Reload(); changed || err != nil {
		t.Errorf("unchanged Reload = %v, %v", changed, err)
	}
	if !c.Info().Generated {
		t.Error("an unchanged Reload dropped Generated from the served pair")
	}

	c.SetNames([]string{"new.example"})
	if changed, err := c.Reload(); !changed || err != nil {
		t.Fatalf("SetNames Reload = %v, %v", changed, err)
	}
	info := c.Info()
	if info.Reason != "names changed" || info.Fingerprint == first || !slices.Contains(info.DNSNames, "new.example") {
		t.Errorf("after SetNames: %+v", info)
	}

	clk.Set(info.NotAfter.Add(-10 * 24 * time.Hour))
	if changed, err := c.Reload(); !changed || err != nil {
		t.Fatalf("expiring Reload = %v, %v", changed, err)
	}
	if got := c.Info(); got.Reason != "expiring" {
		t.Errorf("after expiry: %+v", got)
	}

	// An operator's pair dropped into Dir is taken up and kept.
	writeCASigned(t, filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName), clk.Now().Add(-time.Hour), clk.Now().AddDate(1, 0, 0), "op.example")
	if changed, err := c.Reload(); !changed || err != nil {
		t.Fatalf("operator pair Reload = %v, %v", changed, err)
	}
	if got := c.Info(); got.Source != SourceDir || got.Generated {
		t.Errorf("operator pair: %+v", got)
	}
}

func TestRegenerate(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	dir := t.TempDir()
	c := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clk})
	first := c.Info().Fingerprint
	if err := c.Regenerate(); err != nil {
		t.Fatal(err)
	}
	info := c.Info()
	if info.Fingerprint == first || info.Reason != "forced" || !info.Generated {
		t.Errorf("after Regenerate: %+v", info)
	}
	onDisk, err := Inspect(filepath.Join(dir, DefaultCertName))
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.Fingerprint != info.Fingerprint {
		t.Error("the regenerated pair is not on disk")
	}

	// An operator's pair dropped into Dir before any Reload has seen it.
	writeCASigned(t, filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName), t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "op.example")
	before := readBoth(t, dir)
	if err := c.Regenerate(); !errors.Is(err, ErrNotGenerated) {
		t.Errorf("Regenerate over an operator pair err = %v", err)
	}
	if !bytes.Equal(before, readBoth(t, dir)) {
		t.Error("Regenerate rewrote the operator pair")
	}

	base := t.TempDir()
	cert, key := filepath.Join(base, "c.pem"), filepath.Join(base, "k.pem")
	writeSelfSigned(t, cert, key, []string{"alice"}, t0)
	file := mustLoad(t, Options{CertFile: cert, KeyFile: key, Missing: SelfSignedIfMissing, Clock: clk})
	if err := file.Regenerate(); !errors.Is(err, ErrNotGenerated) {
		t.Errorf("explicit pair Regenerate err = %v", err)
	}
	required := mustLoad(t, Options{Dir: dir, Clock: clk})
	if err := required.Regenerate(); !errors.Is(err, ErrNotGenerated) {
		t.Errorf("RequireFiles Regenerate err = %v", err)
	}
}

func TestInspect(t *testing.T) {
	stubHost(t, "alice", "", nil)
	base := t.TempDir()
	cert, key := filepath.Join(base, "c.pem"), filepath.Join(base, "k.pem")
	writeCASigned(t, cert, key, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "op.example", "www.op.example")
	// A leading non-certificate block is skipped.
	data, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cert, append(pem.EncodeToMemory(&pem.Block{Type: "COMMENT", Bytes: []byte("x")}), data...))

	info, err := Inspect(cert)
	if err != nil {
		t.Fatal(err)
	}
	if info.CertFile != cert || info.KeyFile != "" || info.Source != "" || info.SelfSigned ||
		!slices.Equal(info.DNSNames, []string{"op.example", "www.op.example"}) || info.Subject != "CN=op.example" {
		t.Errorf("info = %+v", info)
	}
	loaded := mustLoad(t, Options{CertFile: cert, KeyFile: key, Clock: clock.NewFake(t0)}).Info()
	if loaded.Fingerprint != info.Fingerprint || len(info.Fingerprint) != 32*3-1 {
		t.Errorf("fingerprint %q, loaded %q", info.Fingerprint, loaded.Fingerprint)
	}
	block, _ := pem.Decode(data)
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(leaf.Raw)
	digest := strings.ToUpper(hex.EncodeToString(sum[:]))
	pairs := make([]string, 0, len(sum))
	for i := 0; i < len(digest); i += 2 {
		pairs = append(pairs, digest[i:i+2])
	}
	if want := strings.Join(pairs, ":"); info.Fingerprint != want {
		t.Errorf("fingerprint %q, want %q", info.Fingerprint, want)
	}

	if _, err := Inspect(filepath.Join(base, "none.pem")); !errors.Is(err, ErrMissing) {
		t.Errorf("missing err = %v", err)
	}
	writeFile(t, key, []byte("no pem here"))
	if _, err := Inspect(key); err == nil {
		t.Error("non-PEM inspected")
	}
}

func TestNotYetValid(t *testing.T) {
	stubHost(t, "alice", "", nil)
	base := t.TempDir()
	cert, key := filepath.Join(base, "c.pem"), filepath.Join(base, "k.pem")
	writeCASigned(t, cert, key, t0.Add(time.Hour), t0.AddDate(1, 0, 0), "op.example")
	if _, err := Load(Options{CertFile: cert, KeyFile: key, Clock: clock.NewFake(t0)}); !errors.Is(err, ErrNotYet) {
		t.Errorf("err = %v, want ErrNotYet", err)
	}
}

func TestHandshakeDuringReload(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	c := mustLoad(t, Options{Dir: t.TempDir(), Missing: SelfSignedIfMissing, Clock: clk})
	srvCfg := c.TLSConfig()

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 5 {
			if err := c.Regenerate(); err != nil {
				t.Error(err)
			}
		}
	})
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvCfg)
	if err != nil {
		t.Skipf("no loopback listener: %v", err)
	}
	defer ln.Close() //nolint:errcheck // nothing more is done with it
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if tc, ok := conn.(*tls.Conn); ok {
				_ = tc.Handshake() //nolint:errcheck // the client side reports the result
			}
			_ = conn.Close() //nolint:errcheck // nothing more is done with it
		}
	}()
	for range 5 {
		cc, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
			InsecureSkipVerify: true,
			MinVersion:         tls.VersionTLS12,
			Time:               clk.Now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := cc.ConnectionState().PeerCertificates[0]; !isSelfSigned(got) {
			t.Error("served certificate is not the generated one")
		}
		_ = cc.Close() //nolint:errcheck // nothing more is done with it
	}
	wg.Wait()
}

func TestConcurrentChanges(t *testing.T) {
	stubHost(t, "alice", "", nil)
	clk := clock.NewFake(t0)
	c := mustLoad(t, Options{Dir: t.TempDir(), Missing: SelfSignedIfMissing, Clock: clk})
	cfg := c.TLSConfig()
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 5 {
				switch (i + j) % 4 {
				case 0:
					if err := c.Regenerate(); err != nil {
						t.Error(err)
					}
				case 1:
					if _, err := c.Reload(); err != nil {
						t.Error(err)
					}
				case 2:
					c.SetNames([]string{"n" + string(rune('a'+j)) + ".example"})
				default:
					if _, err := cfg.GetCertificate(nil); err != nil {
						t.Error(err)
					}
					_ = c.Info()
				}
			}
		})
	}
	wg.Wait()
	if _, err := c.Reload(); err != nil {
		t.Fatal(err)
	}
	onDisk, err := Inspect(c.Info().CertFile)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk.Fingerprint != c.Info().Fingerprint {
		t.Error("the served pair is not the one on disk")
	}
}

func TestTLSConfigIsANewCopy(t *testing.T) {
	stubHost(t, "alice", "", nil)
	c := mustLoad(t, Options{Dir: t.TempDir(), Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	a, b := c.TLSConfig(), c.TLSConfig()
	if a == b || a.MinVersion != tls.VersionTLS12 {
		t.Errorf("configs %p %p, MinVersion %x", a, b, a.MinVersion)
	}
	a.MinVersion = tls.VersionTLS13
	if b.MinVersion != tls.VersionTLS12 {
		t.Error("tightening one config changed another")
	}
}

func TestNormalizeNames(t *testing.T) {
	got := normalizeNames([]string{" Foo.Example ", "foo.example", "[::1]", "::ffff:192.0.2.1", "192.0.2.1", "", "2001:DB8::1"})
	want := []string{"foo.example", "::1", "192.0.2.1", "2001:db8::1"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLookupFQDN(t *testing.T) {
	for cname, want := range map[string]string{
		"alice.example.com.": "alice.example.com",
		"ALICE.":             "",
		"alice":              "",
		"":                   "",
	} {
		stubHost(t, "alice", cname, nil)
		if got := lookupFQDN("alice"); got != want {
			t.Errorf("cname %q: got %q, want %q", cname, got, want)
		}
	}
}

// A certificate with the mark that a CA issued is not one this package
// generated: it is the operator's, even when expiring and not covering the
// names.
func TestCAIssuedCertificateWithMarkIsOperators(t *testing.T) {
	stubHost(t, "alice", "", nil)
	dir := t.TempDir()
	writeCASignedOrg(t, filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName), []string{Mark}, t0.Add(-time.Hour), t0.Add(24*time.Hour), "op.example")
	before := readBoth(t, dir)
	c := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	if info := c.Info(); info.Source != SourceDir || info.Generated || info.SelfSigned {
		t.Errorf("info = %+v", info)
	}
	if err := c.Regenerate(); !errors.Is(err, ErrNotGenerated) {
		t.Errorf("Regenerate err = %v, want ErrNotGenerated", err)
	}
	if !bytes.Equal(before, readBoth(t, dir)) {
		t.Error("the CA-issued pair was rewritten")
	}
}

// A symlink in Dir whose target is missing (an unmounted secrets volume, say)
// is the operator's: an error, never a missing pair to generate.
func TestDanglingSymlinksNeverReplaced(t *testing.T) {
	stubHost(t, "alice", "", nil)
	for _, tc := range []struct {
		name              string
		certLink, keyLink bool
	}{
		{"both", true, true},
		{"certificate", true, false},
		{"key beside a marked certificate", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gone := filepath.Join(t.TempDir(), "unmounted")
			certPath, keyPath := filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)
			if !tc.certLink || !tc.keyLink {
				writeSelfSigned(t, certPath, keyPath, aliceNames, t0)
			}
			links := map[string]bool{certPath: tc.certLink, keyPath: tc.keyLink}
			for path, link := range links {
				if !link {
					continue
				}
				if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(gone, filepath.Base(path)), path); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			_, err := Load(Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
			if err == nil || !strings.Contains(err.Error(), "is a symlink whose target is missing") {
				t.Errorf("Load err = %v, want a symlink whose target is missing", err)
			}
			for path, link := range links {
				if !link {
					continue
				}
				fi, err := os.Lstat(path)
				if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
					t.Errorf("%s was replaced: %v", filepath.Base(path), err)
					continue
				}
				if target, err := os.Readlink(path); err != nil || target != filepath.Join(gone, filepath.Base(path)) {
					t.Errorf("%s now points to %q: %v", filepath.Base(path), target, err)
				}
			}
			if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the symlink target was created: %v", err)
			}
		})
	}
}

// Regenerate refuses a pair it did not generate, even once its files are
// gone.
func TestRegenerateAfterOperatorPairDeleted(t *testing.T) {
	stubHost(t, "alice", "", nil)
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)
	writeCASigned(t, certPath, keyPath, t0.Add(-time.Hour), t0.AddDate(1, 0, 0), "op.example")
	c := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	for _, p := range []string{certPath, keyPath} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Regenerate(); !errors.Is(err, ErrNotGenerated) {
		t.Errorf("Regenerate err = %v, want ErrNotGenerated", err)
	}
	if got := dirEntries(t, dir); len(got) != 0 {
		t.Errorf("Dir holds %v", got)
	}
}

// stubRename replaces the rename that moves a temporary file into place.
func stubRename(t *testing.T, f func(oldpath, newpath string) error) {
	t.Helper()
	old := rename
	t.Cleanup(func() { rename = old })
	rename = f
}

// When the second rename of a first generation fails, the next Load
// recovers. With the certificate renamed first, the failure leaves a marked
// certificate without a key, which is regenerated; a key without a
// certificate would be an error.
func TestSecondRenameFailureRecovers(t *testing.T) {
	stubHost(t, "alice", "", nil)
	dir := t.TempDir()
	opts := Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)}
	calls := 0
	stubRename(t, func(oldpath, newpath string) error {
		calls++
		if calls == 2 {
			return errors.New("injected rename failure")
		}
		return os.Rename(oldpath, newpath)
	})
	if _, err := Load(opts); err == nil {
		t.Fatal("Load succeeded despite the failed rename")
	}
	rename = os.Rename
	c, err := Load(opts)
	if err != nil {
		t.Fatalf("Load after the failed rename: %v", err)
	}
	if info := c.Info(); !info.Generated || info.Source != SourceGenerated {
		t.Errorf("info = %+v", info)
	}
	if _, err := tls.LoadX509KeyPair(filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)); err != nil {
		t.Errorf("the pair on disk does not load: %v", err)
	}
	if got := dirEntries(t, dir); !slices.Equal(got, []string{DefaultCertName, DefaultKeyName}) {
		t.Errorf("Dir holds %v", got)
	}
}

// A regenerated file replaces the old one in a single rename: the old file
// is never removed first, so the pair is never absent.
func TestRegenerateNeverRemovesTargetFirst(t *testing.T) {
	stubHost(t, "alice", "", nil)
	dir := t.TempDir()
	c := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	renamed := 0
	stubRename(t, func(oldpath, newpath string) error {
		renamed++
		if _, err := os.Lstat(newpath); err != nil {
			t.Errorf("%s was absent when renamed into: %v", filepath.Base(newpath), err)
		}
		return os.Rename(oldpath, newpath)
	})
	if err := c.Regenerate(); err != nil {
		t.Fatal(err)
	}
	if renamed != 2 {
		t.Errorf("renamed %d files, want 2", renamed)
	}
}

// Concurrent Loads on one empty Dir agree on one generated pair: one of them
// writes it and the others load it.
func TestConcurrentLoadsOneDir(t *testing.T) {
	stubHost(t, "alice", "", nil)
	const rounds, loaders = 50, 16
	for range rounds {
		dir := t.TempDir()
		opts := Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)}
		infos := make([]Info, loaders)
		errs := make([]error, loaders)
		var wg sync.WaitGroup
		for i := range loaders {
			wg.Go(func() {
				c, err := Load(opts)
				if err != nil {
					errs[i] = err
					return
				}
				infos[i] = c.Info()
			})
		}
		wg.Wait()
		generated := 0
		for i := range loaders {
			if errs[i] != nil {
				t.Fatalf("Load: %v", errs[i])
			}
			if infos[i].Generated {
				generated++
			}
			if infos[i].Fingerprint != infos[0].Fingerprint {
				t.Fatalf("Loads disagree on the pair")
			}
		}
		if generated != 1 {
			t.Fatalf("%d Loads generated a pair, want 1", generated)
		}
		if _, err := tls.LoadX509KeyPair(filepath.Join(dir, DefaultCertName), filepath.Join(dir, DefaultKeyName)); err != nil {
			t.Fatalf("the pair on disk does not load: %v", err)
		}
	}
}

// A symlink in Dir is the operator's: a marked pair it points to loads as it
// is, with Source dir, inside the renewal window and when its names no longer
// match, and is never renewed, regenerated or written through.
func TestSymlinkedMarkedPairIsOperators(t *testing.T) {
	stubHost(t, "alice", "", nil)
	dir, elsewhere := t.TempDir(), t.TempDir()
	writeSelfSigned(t, filepath.Join(elsewhere, DefaultCertName), filepath.Join(elsewhere, DefaultKeyName), aliceNames, t0)
	before := readBoth(t, elsewhere)
	for _, name := range []string{DefaultCertName, DefaultKeyName} {
		if err := os.Symlink(filepath.Join(elsewhere, name), filepath.Join(dir, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	unchanged := func(step string) {
		t.Helper()
		for _, name := range []string{DefaultCertName, DefaultKeyName} {
			path := filepath.Join(dir, name)
			fi, err := os.Lstat(path)
			if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
				t.Errorf("%s: %s was replaced: %v", step, name, err)
				continue
			}
			if target, err := os.Readlink(path); err != nil || target != filepath.Join(elsewhere, name) {
				t.Errorf("%s: %s now points to %q: %v", step, name, target, err)
			}
		}
		if !bytes.Equal(before, readBoth(t, elsewhere)) {
			t.Errorf("%s: the symlink targets were rewritten", step)
		}
	}
	operators := func(step string, c *Certificate) {
		t.Helper()
		if info := c.Info(); info.Generated || info.Source != SourceDir {
			t.Errorf("%s: info = %+v, want Source dir, not generated", step, info)
		}
	}
	clk := clock.NewFake(t0)
	opts := Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clk}
	c := mustLoad(t, opts)
	operators("Load", c)
	if err := c.Regenerate(); !errors.Is(err, ErrNotGenerated) {
		t.Errorf("Regenerate err = %v, want ErrNotGenerated", err)
	}
	unchanged("Regenerate")

	clk.Set(t0.AddDate(validityYears, 0, 0).Add(-10 * 24 * time.Hour))
	if _, err := c.Reload(); err != nil {
		t.Errorf("Reload inside the renewal window: %v", err)
	}
	operators("Reload inside the renewal window", c)
	unchanged("Reload inside the renewal window")
	c = mustLoad(t, opts)
	operators("Load inside the renewal window", c)
	unchanged("Load inside the renewal window")

	clk.Set(t0)
	c.SetNames([]string{"bob.example"})
	if _, err := c.Reload(); err != nil {
		t.Errorf("Reload with names that no longer match: %v", err)
	}
	operators("Reload with names that no longer match", c)
	opts.Names = []string{"bob.example"}
	c = mustLoad(t, opts)
	operators("Load with names that no longer match", c)
	if err := c.Regenerate(); !errors.Is(err, ErrNotGenerated) {
		t.Errorf("Regenerate err = %v, want ErrNotGenerated", err)
	}
	unchanged("names changed")

	clk.Set(t0.AddDate(validityYears, 0, 1))
	if _, err := Load(opts); !errors.Is(err, ErrExpired) {
		t.Errorf("Load of the expired pair err = %v, want ErrExpired", err)
	}
	unchanged("expired")
}

// Two Options naming one directory, one of them through a symlink, share
// the per-Dir lock.
func TestSymlinkedDirSharesLock(t *testing.T) {
	stubHost(t, "alice", "", nil)
	base := t.TempDir()
	dir, link := filepath.Join(base, "tls"), filepath.Join(base, "link")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	a := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	b := mustLoad(t, Options{Dir: link, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	unlock := a.lockDir()
	defer unlock()
	dirLocksMu.Lock()
	mu := dirLocks[b.dirKey]
	dirLocksMu.Unlock()
	if mu == nil || mu.TryLock() {
		t.Errorf("Dir %q and %q do not share a lock (keys %q, %q)", dir, link, a.dirKey, b.dirKey)
		if mu != nil {
			mu.Unlock()
		}
	}
}

// The lock key does not depend on whether Dir exists yet: a Dir under a
// symlinked parent, named through the link and through the real path before
// it is created, shares one lock with a Certificate made after it exists.
func TestUncreatedDirSharesLock(t *testing.T) {
	stubHost(t, "alice", "", nil)
	base := t.TempDir()
	realDir, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	before := make([]*Certificate, 0, 2)
	for _, dir := range []string{filepath.Join(link, "tls"), filepath.Join(realDir, "tls")} {
		c := &Certificate{opts: Options{Dir: dir, Missing: SelfSignedIfMissing}}
		if err := c.resolve(); err != nil {
			t.Fatal(err)
		}
		before = append(before, c)
	}
	after := mustLoad(t, Options{Dir: filepath.Join(link, "tls"), Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	unlock := after.lockDir()
	defer unlock()
	for _, c := range before {
		dirLocksMu.Lock()
		mu := dirLocks[c.dirKey]
		dirLocksMu.Unlock()
		if mu == nil || mu.TryLock() {
			t.Errorf("Dir %q resolved before it existed does not share the lock (keys %q, %q)", c.opts.Dir, c.dirKey, after.dirKey)
			if mu != nil {
				mu.Unlock()
			}
		}
	}
}

// A Dir with ".." after a symlink is cleaned once and used everywhere: the
// directory created is the one written to, not the one the kernel resolves.
func TestDirDotDotAfterSymlink(t *testing.T) {
	stubHost(t, "alice", "", nil)
	base := t.TempDir()
	target := filepath.Join(base, "releases", "v3")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(base, "app")
	if err := os.Mkdir(app, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(app, "current")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	dir := filepath.Join(app, "current") + "/../tls"
	c := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
	want := filepath.Join(app, "tls")
	if info := c.Info(); info.CertFile != filepath.Join(want, DefaultCertName) ||
		info.KeyFile != filepath.Join(want, DefaultKeyName) {
		t.Errorf("pair at %s and %s, want it in %s", info.CertFile, info.KeyFile, want)
	}
	for _, name := range []string{DefaultCertName, DefaultKeyName} {
		if _, err := os.Stat(filepath.Join(want, name)); err != nil {
			t.Errorf("%s not written to %s: %v", name, want, err)
		}
	}
	stray := filepath.Join(base, "releases", "tls")
	if _, err := os.Lstat(stray); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s was created (err %v), not the directory written to", stray, err)
	}
}

func TestNamesMustBeFileNames(t *testing.T) {
	stubHost(t, "alice", "", nil)
	for _, name := range []string{"../outside.pem", "sub/cert.pem", "..", "."} {
		for _, field := range []string{"CertName", "KeyName"} {
			t.Run(field+"="+name, func(t *testing.T) {
				base := t.TempDir()
				dir := filepath.Join(base, "tls")
				opts := Options{Dir: dir, Missing: SelfSignedIfMissing}
				if field == "CertName" {
					opts.CertName = name
				} else {
					opts.KeyName = name
				}
				_, err := Load(opts)
				if err == nil || !strings.Contains(err.Error(), "must be file names in Dir") {
					t.Errorf("%s %q: err %v, want the file-name rejection", field, name, err)
				}
				if entries := dirEntries(t, base); len(entries) != 0 {
					t.Errorf("files written: %v", entries)
				}
			})
		}
	}
}

// A RequireFiles Load or Reload on a Dir whose pair another Certificate is
// regenerating waits for both files: run between the certificate's rename
// and the key's, it would read a certificate that does not match its key.
func TestRequireFilesWaitsForRegenerate(t *testing.T) {
	stubHost(t, "alice", "", nil)
	for _, reload := range []bool{false, true} {
		name := "Load"
		if reload {
			name = "Reload"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			kept := mustLoad(t, Options{Dir: dir, Missing: SelfSignedIfMissing, Clock: clock.NewFake(t0)})
			reader := mustLoad(t, Options{Dir: dir, Missing: RequireFiles, Clock: clock.NewFake(t0)})
			var readErr error
			done := make(chan struct{})
			calls := 0
			stubRename(t, func(oldpath, newpath string) error {
				if err := os.Rename(oldpath, newpath); err != nil {
					return err
				}
				calls++
				if calls != 1 {
					return nil
				}
				go func() {
					defer close(done)
					if reload {
						_, readErr = reader.Reload()
					} else {
						_, readErr = Load(Options{Dir: dir, Missing: RequireFiles, Clock: clock.NewFake(t0)})
					}
				}()
				select {
				case <-done:
				case <-time.After(200 * time.Millisecond):
				}
				return nil
			})
			if err := kept.Regenerate(); err != nil {
				t.Fatal(err)
			}
			<-done
			if readErr != nil {
				t.Fatalf("%s during Regenerate: %v", name, readErr)
			}
		})
	}
}

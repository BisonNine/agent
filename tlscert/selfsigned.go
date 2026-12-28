/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package tlscert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The host lookups, replaced in tests so they need no DNS.
var (
	hostname       = os.Hostname
	interfaceAddrs = net.InterfaceAddrs
	lookupCNAME    = net.DefaultResolver.LookupCNAME
)

// rename moves a temporary file into place, replaced in tests to make it fail.
var rename = os.Rename

const cnameTimeout = 2 * time.Second

// expectedNames are the names a generated certificate covers: the hostname,
// its FQDN, the interface addresses, Options.Names and the loopback names.
func (c *Certificate) expectedNames() []string {
	var raw []string
	if host, err := hostname(); err == nil && host != "" {
		raw = append(raw, host)
		if fqdn := lookupFQDN(host); fqdn != "" {
			raw = append(raw, fqdn)
		}
	}
	raw = append(raw, interfaceIPs()...)
	raw = append(raw, c.names...)
	raw = append(raw, "localhost", "127.0.0.1", "::1")
	return normalizeNames(raw)
}

func lookupFQDN(host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), cnameTimeout)
	defer cancel()
	cname, err := lookupCNAME(ctx, host)
	if err != nil {
		return ""
	}
	fqdn := strings.ToLower(strings.TrimSuffix(cname, "."))
	if !strings.Contains(fqdn, ".") || fqdn == strings.ToLower(host) {
		return ""
	}
	return fqdn
}

// interfaceIPs are the addresses of the host's interfaces, without loopback,
// link-local and unspecified ones.
func interfaceIPs() []string {
	addrs, err := interfaceAddrs()
	if err != nil {
		return nil
	}
	var ips []string
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		default:
			continue
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			continue
		}
		ips = append(ips, ip.String())
	}
	return ips
}

// normalizeNames lower-cases names, strips IPv6 brackets, writes IPv4
// addresses in their 4-byte form and drops empty names and duplicates,
// keeping the first occurrence.
func normalizeNames(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, n := range raw {
		n = strings.ToLower(strings.TrimSpace(n))
		n = strings.TrimSuffix(strings.TrimPrefix(n, "["), "]")
		if ip := net.ParseIP(n); ip != nil {
			n = ip.String()
		}
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// covers reports whether cert names every one of names.
func covers(cert *x509.Certificate, names []string) bool {
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			if !slices.ContainsFunc(cert.IPAddresses, ip.Equal) {
				return false
			}
			continue
		}
		if !slices.ContainsFunc(cert.DNSNames, func(d string) bool { return strings.EqualFold(d, n) }) {
			return false
		}
	}
	return true
}

// newSelfSigned returns a PEM certificate and PKCS#8 key: ECDSA P-256, valid
// from five minutes before now for validityYears, for server authentication,
// with the first name as its common name and Mark as its organization.
func newSelfSigned(names []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("tlscert: generate key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, fmt.Errorf("tlscert: generate serial: %w", err)
	}
	var dnsNames []string
	var ips []net.IP
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			ips = append(ips, ip)
		} else {
			dnsNames = append(dnsNames, n)
		}
	}
	cn := ""
	switch {
	case len(dnsNames) > 0:
		cn = dnsNames[0]
	case len(ips) > 0:
		cn = ips[0].String()
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{Mark}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(validityYears, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("tlscert: create certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("tlscert: encode key: %w", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, nil
}

// ensureDir creates dir, and any missing parents, each with mode exactly,
// when it does not exist. Existing directories are left as they are.
func ensureDir(dir string, mode fs.FileMode) error {
	fi, err := os.Stat(dir)
	if err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("tlscert: %s is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("tlscert: %w", err)
	}
	var missing []string
	for p := dir; ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("tlscert: %w", err)
		}
		missing = append(missing, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	if err := os.MkdirAll(dir, mode); err != nil {
		return fmt.Errorf("tlscert: %w", err)
	}
	for _, p := range missing {
		if err := os.Chmod(p, mode); err != nil {
			return fmt.Errorf("tlscert: %w", err)
		}
	}
	return nil
}

// writePair writes the certificate and key through temporary files in their
// directories, each set to its mode before any data is written, whatever the
// umask: the certificate to mode, the key to mode without the "other" bits.
// Both temporary files are written before either is renamed, and the
// certificate is renamed first: if the key's rename fails, the new marked
// certificate sits beside the old key or none, and the next Load or Reload
// regenerates the pair as unloadable.
func writePair(certPath string, certPEM []byte, keyPath string, keyPEM []byte, mode fs.FileMode) error {
	certTmp, err := writeTemp(certPath, certPEM, mode)
	if err != nil {
		return err
	}
	keyTmp, err := writeTemp(keyPath, keyPEM, mode&^0o007)
	if err != nil {
		_ = os.Remove(certTmp) //nolint:errcheck // the write already failed; a leftover temporary file is harmless
		return err
	}
	if err := rename(certTmp, certPath); err != nil {
		_ = os.Remove(certTmp) //nolint:errcheck // the rename already failed; a leftover temporary file is harmless
		_ = os.Remove(keyTmp)  //nolint:errcheck // as above
		return fmt.Errorf("tlscert: %w", err)
	}
	if err := rename(keyTmp, keyPath); err != nil {
		_ = os.Remove(keyTmp) //nolint:errcheck // the rename already failed; a leftover temporary file is harmless
		return fmt.Errorf("tlscert: %w", err)
	}
	return nil
}

// writeTemp writes data to a new temporary file beside path, set to mode
// before any data is written, and returns its name.
func writeTemp(path string, data []byte, mode fs.FileMode) (name string, err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return "", fmt.Errorf("tlscert: %w", err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()      //nolint:errcheck // the write already failed; this only releases the file
			_ = os.Remove(tmp) //nolint:errcheck // the write already failed; a leftover temporary file is harmless
		}
	}()
	if err := f.Chmod(mode); err != nil {
		return "", fmt.Errorf("tlscert: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		return "", fmt.Errorf("tlscert: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("tlscert: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("tlscert: %w", err)
	}
	return tmp, nil
}

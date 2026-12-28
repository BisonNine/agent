/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package tlscert

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Inspect describes the first certificate in a PEM file, without reading or
// checking a key. Source and KeyFile are empty; Generated is false.
func Inspect(certPath string) (Info, error) {
	data, err := readFile(certPath)
	if err != nil {
		return Info{}, err
	}
	cert, err := parseFirstCert(data)
	if err != nil {
		return Info{}, fmt.Errorf("tlscert: %s: %w", certPath, err)
	}
	info := describe(cert)
	info.CertFile = certPath
	return info, nil
}

// Fingerprint is the SHA-256 of the certificate's DER bytes, as upper-case
// hex pairs separated by colons.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

func parseFirstCert(data []byte) (*x509.Certificate, error) {
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			return nil, errors.New("no CERTIFICATE block in PEM data")
		}
		if block.Type == "CERTIFICATE" {
			return x509.ParseCertificate(block.Bytes)
		}
	}
}

func isSelfSigned(cert *x509.Certificate) bool {
	return bytes.Equal(cert.RawIssuer, cert.RawSubject) &&
		cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) == nil
}

// isMarked reports whether this package generated cert: it is self-signed
// and its Subject Organization is Mark.
func isMarked(cert *x509.Certificate) bool {
	return slices.Equal(cert.Subject.Organization, []string{Mark}) && isSelfSigned(cert)
}

func describe(cert *x509.Certificate) Info {
	ips := make([]string, len(cert.IPAddresses))
	for i, ip := range cert.IPAddresses {
		ips[i] = ip.String()
	}
	return Info{
		Subject:     cert.Subject.String(),
		DNSNames:    append([]string(nil), cert.DNSNames...),
		IPAddresses: ips,
		NotBefore:   cert.NotBefore,
		NotAfter:    cert.NotAfter,
		Fingerprint: Fingerprint(cert),
		SelfSigned:  isSelfSigned(cert),
	}
}

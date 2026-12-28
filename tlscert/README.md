# tlscert

`go.bison9.com/agent/tlscert` finds, loads and serves a server's TLS
certificate, and can generate a self-signed one. It imports only `fsmode`,
`clock` and the standard library, and does not log: the caller logs `Info`
after `Load`, and after a `Reload` that changed the certificate.

## Where the pair comes from

`Load(Options)` takes the first of these that is set:

1. `CertFile` and `KeyFile` (from flags, say).
2. The environment variables named by `EnvCert` and `EnvKey`, when either
   holds a value.
3. `Dir/CertName` and `Dir/KeyName` (`cert.pem` and `key.pem` by default).

Each is both-or-neither (`ErrHalfPair`). A pair must parse, its key must
match, and the certificate must be valid now (`ErrExpired`, `ErrNotYet`).

## When it is missing

- Explicit and environment paths that do not exist are always an error
  (`ErrMissing`). The package never writes to a path the operator named.
- For the pair in `Dir`, `Missing` decides: `RequireFiles` returns
  `ErrMissing`; `SelfSignedIfMissing` generates a self-signed pair.
- With `SelfSignedIfMissing`, a self-signed pair in `Dir` is replaced when it
  expires within 30 days, no longer covers the expected names, has lost its
  key, or is not yet valid. A pair in `Dir` that is not self-signed (one a
  CA issued) is loaded as it is and never replaced; if it does not load,
  `Load` fails.
- Nothing is replaced unless the files on disk, checked right before
  writing, are a self-signed certificate with its own key or no key. A key
  that does not match the certificate (an operator part way through
  replacing the pair, say), or a key with no certificate, is an error and
  both files are left alone.

## The self-signed certificate

ECDSA P-256 with a PKCS#8 key, a random 127-bit serial, valid from five
minutes ago for ten years, for server authentication, not a CA. Its names
are the hostname, its FQDN (a CNAME lookup with a 2 s timeout), the
interface addresses other than loopback and link-local, `Options.Names`,
then `localhost`, `127.0.0.1` and `::1`; the common name is the first DNS
name.

`Dir`, when the package creates it, and both files are given `Options.Modes`
exactly, whatever the umask (0700 and 0600 by default). Each file is written
to a temporary file set to its mode first and renamed into place.

## Serving and changes

- `TLSConfig()` returns a new `*tls.Config` each call: TLS 1.2 or later,
  with `GetCertificate` serving the current pair. It is the caller's to
  tighten.
- `Info()` describes the pair being served: its `Source` (`file`, `env`,
  `dir` or `generated`), names, validity, SHA-256 `Fingerprint`, and whether
  it was `Generated` and why (`Reason`).
- `Reload()` reloads the files when their size, modification time or
  symlink target changed; a pair that fails to load leaves the old one
  serving. For a generated pair it also regenerates as `Load` would.
  A replacement that keeps both the size and the modification time is not
  seen. For a generated pair each call looks up the expected names
  (including the CNAME, up to 2 s) while holding the lock that `SetNames`
  and `Regenerate` also take; serving is never blocked. Watching, polling
  and expiry alerts are the caller's: call `Reload` on your own ticker and
  read `Info().NotAfter`.
- `Regenerate()` forces a new self-signed pair (`ErrNotGenerated` unless the
  pair is a generated one).
- `SetNames(names)` replaces `Options.Names` for the next regeneration.
- `Inspect(path)` describes the first certificate in a PEM file, without a
  key.

```go
c, err := tlscert.Load(tlscert.Options{
	CertFile: certFlag, KeyFile: keyFlag,
	EnvCert: "APP_TLS_CERT", EnvKey: "APP_TLS_KEY",
	Dir:     "/var/lib/app/tls",
	Missing: tlscert.SelfSignedIfMissing,
})
if err != nil {
	return err
}
srv.TLSConfig = c.TLSConfig()
err = srv.ListenAndServeTLS("", "")
```

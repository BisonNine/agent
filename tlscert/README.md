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
   `Dir` is cleaned lexically first, so `a/b/../c` is `a/c` whatever `a/b`
   links to. `CertName` and `KeyName` must be plain file names in `Dir`: a
   name with a path separator, `.` or `..` is an error.

Each is both-or-neither (`ErrHalfPair`). A pair must parse, its key must
match, and the certificate must be valid now (`ErrExpired`, `ErrNotYet`).

## When it is missing

- Explicit and environment paths that do not exist are always an error
  (`ErrMissing`). The package never writes to a path the operator named.
- For the pair in `Dir`, `Missing` decides: `RequireFiles` returns
  `ErrMissing`; `SelfSignedIfMissing` generates a self-signed pair.
- With `SelfSignedIfMissing`, a pair in `Dir` whose certificate carries the
  package's mark (below) is replaced when it expires within 30 days, no
  longer covers the expected names, has lost its key, has a key that does
  not match or does not parse, or is not yet valid.
- A pair in `Dir` without the mark is the operator's, whether a CA issued it
  or it is self-signed (`openssl req -x509`, say). It is loaded as it is and
  never written: not renewed, not regenerated (`Regenerate` returns
  `ErrNotGenerated`), not replaced when its names differ. If it does not
  load (expired, not yet valid, a key that does not match), `Load` fails.
- Nothing is written unless the files on disk, checked right before
  writing, are absent or a marked certificate. A key with no certificate,
  a key that cannot be read, or a certificate that does not parse, is an
  error and both files are left alone.
- A symlink in `Dir` (either file) is the operator's, even when it points
  to a marked pair: the pair is loaded as it is with `Source` `dir`, never
  renewed or replaced when its names differ (`Regenerate` returns
  `ErrNotGenerated`), and `Load` fails only when it is invalid. A symlink
  whose target is missing is an error, never a missing pair.
- A `Dir` belongs to one process. Within it, every `Load`, `Reload` and
  `Regenerate` of a pair in the same `Dir` (with symlinks in its path
  resolved), with `RequireFiles` or `SelfSignedIfMissing`, is serialised, so
  concurrent callers agree on one pair and never read one half-written.
  Two processes sharing a `Dir` is unsupported.

## The mark

Every certificate the package generates has the Subject Organization
`go.bison9.com/agent/tlscert` (the constant `Mark`) and is self-signed. Only
such a certificate is ever renewed or written over. The mark is a Subject
field rather than a private extension because the package has no registered
OID arc of its own to put one under. An operator's self-signed certificate
whose Subject Organization is `go.bison9.com/agent/tlscert` is therefore
treated as generated, and may be overwritten.

**Migration:** a self-signed pair generated before the mark existed (an
existing `self-signed.crt`, say) has no mark, so it is now treated as the
operator's and is never renewed. Delete both files once; the next `Load`
generates a marked pair and keeps it current from then on.

## The self-signed certificate

ECDSA P-256 with a PKCS#8 key, a random 127-bit serial, valid from five
minutes ago for ten years, for server authentication, not a CA. Its names
are the hostname, its FQDN (a CNAME lookup with a 2 s timeout), the
interface addresses other than loopback and link-local, `Options.Names`,
then `localhost`, `127.0.0.1` and `::1`; the common name is the first DNS
name and the organization is `Mark`.

`Dir` and any missing parents, when the package creates them, and both
files are given `Options.Modes` exactly, whatever the umask (0700 and 0600
by default); a directory that already exists is left as it is. The key
never gets the "other" bits: it takes `Modes.File &^ 0o007`, so `File: 0o644`
gives a 0644 certificate and a 0640 key. The key keeps the group bits, so it
may be group-readable (`root:canban` 0640, say), but it is never
world-readable. Both files are written to temporary files in `Dir`, set to
their mode first, and only then renamed into place, the certificate first.
If the key's rename fails, the new marked certificate sits beside the old
key, and the next `Load` or `Reload` regenerates the pair.

## Serving and changes

- `TLSConfig()` returns a new `*tls.Config` each call: TLS 1.2 or later,
  with `GetCertificate` serving the current pair. It is the caller's to
  tighten.
- `Info()` describes the pair being served: its `Source` (`file`, `env`,
  `dir` for a pair in `Dir` the package does not keep, or `generated`),
  names, validity, SHA-256 `Fingerprint`, and whether it was `Generated`
  and why (`Reason`).
- `Reload()` reloads the files when their size, modification time or
  symlink target changed; a pair that fails to load leaves the old one
  serving. For a generated pair it also regenerates as `Load` would.
  A replacement that keeps both the size and the modification time is not
  seen. For a generated pair each call looks up the expected names
  (including the CNAME, up to 2 s) while holding the lock that `SetNames`
  and `Regenerate` also take; serving is never blocked. Watching, polling
  and expiry alerts are the caller's: call `Reload` on your own ticker and
  read `Info().NotAfter`.
- `Regenerate()` forces a new self-signed pair. It returns `ErrNotGenerated`
  unless the pair being served is a generated one. The files on disk are
  then checked as before any write: a symlinked or unmarked certificate
  gives `ErrNotGenerated`, an absent pair is regenerated, and any other
  problem returns its own error.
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

# Security policy

xtrachain runs as a service account that can read a database datadir and, on a
restore, move it aside through a small root helper. It keeps a MySQL password
encrypted at rest and protects the web UI with its own login. A report about any
of that is welcome.

## Contents

- [Supported versions](#supported-versions)
- [Reporting a vulnerability](#reporting-a-vulnerability)
- [Scope](#scope)
- [Application security and reliability](#application-security-and-reliability)
- [Repository security and supply chain](#repository-security-and-supply-chain)
- [Deployment requirements](#deployment-requirements)
- [Compliance note](#compliance-note)

## Supported versions

| Version | Supported |
| --- | --- |
| 0.4.x | yes |
| 0.3.x and older | no |

Fixes go into the newest release. There are no backports to older tags.

## Reporting a vulnerability

**Do not open a public issue.** Use GitHub's private reporting at
<https://github.com/Roaphy/xtrachain/security/advisories/new> (the repository's
**Security** tab → **Report a vulnerability**). That opens a private advisory
only the maintainer can see. It keeps the details out of the issue tracker until
there is a fix and a release.

Please include:

- the version (`xtrachain --version`), the distribution, and whether the UI was
  reachable from another machine at the time;
- what an attacker gains: read the datadir, run a restore, read the stored
  MySQL password, log in without the password, and so on;
- the smallest reproduction you have: the request, the config keys involved, the
  command, or the log line.

You can expect an acknowledgement within a few days, an assessment of whether it
is in scope, and a release note that credits you unless you ask otherwise.

## Scope

In scope:

- the xtrachain binary, web UI, CLI, packaging files and helper scripts in this
  repository;
- authentication, sessions, password storage and login limits;
- access checks on backups, restores, config, logs and state files;
- backup and restore integrity checks and rollback;
- the `xtrachain-datadir` root helper and the sudoers rules shipped with it.

Out of scope:

- anything that needs root or the `xtrachain` service account already, since
  both can read the backups and the config directly;
- a UI deliberately bound to `0.0.0.0` or exposed to the internet without a VPN,
  TLS proxy or SSH tunnel; the README explains the intended setup, and the
  service logs a warning when it is not on loopback;
- the default `admin`/`admin` login before it has been changed: the UI refuses
  everything but the change form until it is.

## Application security and reliability

xtrachain is designed with secure coding and reliability practices aligned with
OWASP ASVS, the NCA Secure Coding guidelines and ISO/IEC 25010 principles. This
is a design alignment, not a certification, formal audit or compliance claim.

What the code does:

- **Backup integrity:** every finished backup stores a SHA-256 manifest of its
  data files. Verify, validate and restore refuse a changed or missing file.
  Chains are checked by LSN from the full backup to the last increment. A backup
  with no end checkpoint, a full backup with no system tablespace, or an
  increment that breaks the chain is marked failed.
- **Safe restore:** validate prepares a copy in `stage_root` and proves the
  chain restores without touching the datadir, live backups or MySQL. Restore
  checks that the prepared copy ends at the requested backup before it writes,
  refuses a non-empty datadir without `--force`, and writes only to the datadir
  or a path in `restore_roots`.
- **Copy check and rollback:** after a restore, every copied data file is
  compared with the prepared backup by SHA-256 and size. On a failed copy or a
  mismatch, the preserved datadir is put back. Before a backup or staged copy
  starts, xtrachain checks for free space and datadir read access.
- **Encryption keys:** the backup encryption key is copied per backup into a
  `0700`/`0600` key store. Key rotation keeps old chains readable, and a wrong
  key fails validation before a restore writes anything.
- **Jobs and state:** one job runs at a time, and a job record left by a dead
  process does not block new jobs. A file lock on the backup root stops two
  processes from running a backup or restore together. Config, job, schedule,
  activity and login-limit state files are written to a temporary file and
  renamed. A `backup_root` change moves the state folder copy-first, saves, and
  only then removes the old copy.
- **Names and paths:** backup names must match the fixed
  `YYYYmmdd-HHMMSS-(full|inc)` pattern. Job log paths reject traversal, and
  delete and prune follow the chain so a base backup is never removed while
  increments depend on it.
- **Secrets:** the MySQL password is stored encrypted in the config
  (RSA-OAEP with SHA-256, a 4096-bit RSA private key in a `0600` PEM file, no
  clear text). Values from the earlier AES-256-CBC/PBKDF2 scheme still decrypt
  with the old key; after migration that key is kept beside the RSA key as
  `<keyfile>.legacy` (mode `0600`). A plain `ui.auth_token` from an old config
  is hashed with SHA-256 and removed on load.
- **UI login:** the login record is a salted PBKDF2-HMAC-SHA256 hash (120,000
  iterations) in a `0600` file. The password rule needs 12+ characters with four
  character kinds and rejects repeats, sequences, the user name and common
  words. The default `admin`/`admin` login must be changed first.
- **Sessions and limits:** every UI page and API route needs a login except the
  sign-in files. The session cookie is `HttpOnly` and `SameSite=Lax`, and gets
  `Secure` behind a local TLS proxy. A session ends after 30 idle minutes.
  Sign-out is a POST. A password change ends other sessions. Failed logins are
  limited per address (5 failures lock it for an hour) and across all addresses
  (30 failures in 10 minutes lock everyone for a minute). The counts survive a
  restart.
- **Web and command safety:** requests pass Host and Origin checks. The UI sends
  a Content-Security-Policy, `X-Content-Type-Options: nosniff`,
  `X-Frame-Options: DENY`, `Permissions-Policy` and, behind a TLS proxy, HSTS.
  It has no inline CSS or JavaScript. Commands run as argument lists, not
  through a shell. The `xtrachain-datadir` helper accepts only a plain directory
  with a sensible parent and a plain `user:group` owner. The sudoers file allows
  only the datadir helper and the database restart/start command. Security
  events are logged with the user, source address, result and time.

## Repository security and supply chain

GitHub runs these automated checks on the repository:

| Control | What it does | When it runs |
| --- | --- | --- |
| Branch ruleset | Stops deletion and force pushes on `main`, requires linear history, a pull request with one code-owner approval and approval of the last push, dismisses stale reviews, and requires the Go tests, CodeQL checks and OSV pull-request check with the branch up to date | Always on `main` |
| Tests | Runs the shared Go checks from `Roaphy/.github` in `.github/workflows/tests.yml`: `gofmt`, `go vet`, `go test -race`, `golangci-lint` v2 and `govulncheck` | Push to `main`, pull requests and manual runs |
| CodeQL code scanning | Runs the pinned advanced workflow in `.github/workflows/codeql.yml` for Actions, Go and JavaScript/TypeScript, finds code security issues and uploads SARIF to Code Scanning. Code scanning default setup is off because this advanced workflow handles it | Push and pull request to `main`, weekly schedule and manual run |
| CodeQL Code Quality | Uses its own default setup for Go and JavaScript/TypeScript to find maintainability and quality issues | Push, pull request and weekly schedule |
| OSV-Scanner | Runs in the shared security workflow in `.github/workflows/security.yml`; scans Go module dependencies in `go.mod` (and `go.sum` when present), uploads SARIF to Code Scanning, and fails a pull request that adds a new vulnerability | Push to `main`, pull requests and weekly schedule |
| OpenSSF Scorecard | Runs in the shared security workflow in `.github/workflows/security.yml`; checks repository security practices, publishes results and uploads SARIF to Code Scanning | Push to `main`, weekly schedule and manual runs |
| Package scanning | Builds the EL8/EL9 RPM and amd64 DEB packages in `.github/workflows/security-scans.yml` and scans their root filesystems with Trivy; uploads SARIF to Code Scanning and never blocks a pull request | Pull requests, weekly schedule and manual runs |
| Roaphy Gate | Runs the shared Roaphy organization compliance Gate in `.github/workflows/gate.yml` with `strict: false` (Incubating tier, findings are warnings) | Push to `main`, pull requests and manual runs |
| Dependabot | Raises alerts and opens security updates and weekly grouped version updates for Go modules and GitHub Actions | Continuous alerts; weekly update checks |
| Secret scanning | Finds committed secrets and blocks pushes with known secret patterns | Push and repository history |

The `main` ruleset requires a pull request with one approving review from a code
owner in `.github/CODEOWNERS` and approval of the most recent push. The
repository admin role can bypass the rules only by merging a pull request, so a
single maintainer can merge their own changes with an audit trail. Add a second
reviewer when another maintainer is available.

Repository settings also enable the dependency graph, Dependabot alerts and
security updates, private vulnerability reporting, and secret scanning push
protection. Non-provider secret patterns and validity checks need GitHub Secret
Protection on an organization-owned repository, so they stay disabled here.

The Go code includes a native fuzz target (`FuzzCleanPath` in
`internal/config`) for path cleaning checks. Run a short fuzz session with
`go test -fuzz=FuzzCleanPath -fuzztime=30s ./internal/config`.

All workflow actions and reusable workflow calls are pinned to full commit SHAs
with version comments. Workflows use read-only default permissions, and write
permissions apply only to the job that needs them.

### Release build provenance

On a `v*` tag, `.github/workflows/release.yml` builds the Linux amd64 CLI
binary, a `.tar.gz` archive with the web assets and SHA-256 checksums, EL8 and
EL9 x86_64 RPM packages and the amd64 Debian package. It uses `actions/attest`
to create SLSA build provenance attestations for the CLI binary, archive, RPM
packages and Debian package, then uploads them to the GitHub Release. Because
the repository is public, GitHub Artifact Attestations works without GitHub
Enterprise Cloud. The Debian package is built in the workflow with
`packaging/build-deb-go.sh`.

Verify a release file after download:

```bash
gh attestation verify xtrachain_<version>_linux_amd64.tar.gz --repo Roaphy/xtrachain
gh attestation verify xtrachain-<version>-1.el9.x86_64.rpm --repo Roaphy/xtrachain
gh attestation verify xtrachain_<version>-1_amd64.deb --repo Roaphy/xtrachain
```

Use the actual version and the `.el8` RPM name where it applies. Attestations
are available for files produced by the tag release workflow. The release
checksums file covers the CLI binary and archive.

## Deployment requirements

- TLS in front of the UI. The app speaks HTTP and trusts no forwarding header
  except `X-Forwarded-Proto` from a proxy on the same host. Keep the UI on
  loopback, a VPN or an SSH tunnel until a TLS proxy is in front.
- Network controls such as a firewall or a web application firewall, and a
  network segment for the UI.
- Multi-factor authentication for remote and privileged access. The app has one
  password factor; put it behind an MFA VPN or SSO proxy, or add TOTP before
  exposing it.
- Central log collection and retention. The app writes one log file; ship it off
  the host.
- A dedicated service account, not root. The package creates `xtrachain` for
  this.
- Key management: generation, backup, rotation and revocation. Keep the backup
  key and its `.d` directory safe; without them encrypted backups cannot be read.
- Patching, vulnerability management, dynamic application security testing
  (DAST) and periodic penetration testing of the deployed service. The
  repository has CodeQL, OSV-Scanner and secret scanning, but those checks do
  not test your running deployment or your host.
- Password expiry and history. The app has neither; an operator can change the
  password at any time.
- Code review and change management for your deployment process. The repository
  ruleset blocks direct changes, requires a code-owner approval and passing
  checks with the branch up to date, and dismisses stale reviews. The
  repository admin role can bypass the rules only by merging a pull request, so
  review changes in your deployment process and add a second reviewer when
  another maintainer is available.

## Compliance note

Organizational compliance, such as with NCA ECC-2:2024, depends on your own
infrastructure, deployment configuration and governance. xtrachain supplies the
application-level controls above, not a certified or audited product. TLS,
network controls, MFA, log retention, key management, patching and change
management remain with the operator.

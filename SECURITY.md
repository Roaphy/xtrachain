# Security policy

xtrachain runs as a service account that can read a database datadir and, on a
restore, move it aside through a small root helper. It also keeps a MySQL
password encrypted at rest and a web UI login. A report about any of that is
welcome.

## Supported versions

| Version | Supported |
| --- | --- |
| 0.3.x | yes, until the next minor release |
| 0.2.x and older | no |

Fixes go into the newest release; there are no backports to older tags.

## Reporting a vulnerability

**Do not open a public issue.** Use GitHub's private reporting: the repository's
**Security** tab → **Report a vulnerability**, which opens a private advisory
only the maintainer can see. That keeps the details out of the issue tracker
until there is a fix and a release.

Please include:

- the version (`xtrachain --version`), the distribution, and whether the UI was
  reachable from another machine at the time;
- what an attacker gains — read the datadir, run a restore, read the stored
  MySQL password, log in without the password, and so on;
- the smallest reproduction you have: the request, the config keys involved, or
  the command.

You can expect an acknowledgement within a few days, an assessment of whether it
is in scope, and a release note that credits you unless you ask otherwise.

## Out of scope

- Anything that needs root or the `xtrachain` service account already, since
  both can read the backups and the config directly.
- A UI deliberately bound to `0.0.0.0` or exposed to the internet without a VPN
  or an SSH tunnel; the README says to keep it on loopback or behind one, and the
  service logs a warning when it is not.
- The default `admin`/`admin` login before it has been changed: the UI refuses
  everything but the change form until it is.

## NCA ECC-2:2024 and the NCA Secure Coding Standard

The code follows the application-level controls of the NCA Secure Coding
Standard (Table A) and the web application controls of ECC-2:2024. The code does
not make a deployment compliant on its own.

What the code does:

- authentication on every page and API route, one server-side session, an idle
  timeout, a password change that ends other sessions, and a per-address lockout
  (A1, A7, ECC 2-2-3-1, 2-2-3-3);
- a password policy with four character kinds, no repeats, no sequences, no user
  name and no common password (A7-28, A7-29);
- PBKDF2-SHA256 hashes, a random salt per record, `0600` records, sealed backups
  and key files, and random tokens from the OS (A2, ECC 2-8);
- server-side validation and no shell, so backup and restore commands are
  argument lists, and paths stay inside the configured roots (A3, A6-17,
  A6-19);
- JSON only, `textContent` in the UI, CSP, `nosniff` and frame denial (A3-4,
  A5-11, A5-13);
- one log for security events, with the user, source address, result and time
  (A9-6, A9-7).

What the deployment must add:

- TLS in front of the UI (ECC 2-15-3-3, A7-4, A7-39). The app speaks HTTP and
  trusts no forwarding header. Keep it on loopback, a VPN or an SSH tunnel until
  a proxy terminates TLS.
- A web application firewall (ECC 2-15-3-1) and a network segment for the UI.
- Multi-factor authentication for remote and privileged access (ECC 2-2-3-2).
  The app has one password factor; put it behind an MFA-capable VPN or SSO
  proxy, or add TOTP before exposing it.
- A SIEM with at least 12 months of log retention (ECC 2-12). The app writes one
  log file; ship it off the host.
- A dedicated service account, not root (ECC 2-2-3-3). The UI needs the datadir
  and the root helper, not a root shell.
- Key management: generation, backup, rotation and revocation (A2-6, A2-9).
  Changing the backup key makes older backups unreadable, so keep the old key
  while it is still needed for restores.
- Vulnerability management, patching, SAST/DAST and a penetration test (ECC
  2-10, 2-11, A6).
- Password expiry and history (A7-13, A7-20). The app has neither; an operator
  can change the password at any time.
- A secure development life cycle, code review and secret scanning (ECC
  1-6-3-1, A6).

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

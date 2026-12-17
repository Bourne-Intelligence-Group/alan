# Security policy

ALAN is a v0 library; the latest release is listed in the [README](README.md). Security fixes land on the `main` branch and ship in the next release. For a material vulnerability the maintainer may issue an expedited patch release; there are no long-lived release branches or routine backports.

## Report a vulnerability

Please report security problems privately, not in a public issue. Use **Report a vulnerability** on this repository's [Security tab](https://github.com/Bourne-Intelligence-Group/alan/security/advisories/new). If that is not available to you, email hello@bourneintelligence.ai with "ALAN security" in the subject.

Include the commit you tested, the Go version and platform, and the smallest program or store that shows the problem. You should get an acknowledgement within five business days.

## What counts

ALAN's documented guarantees are narrow, and a report is most useful when it breaks one of them. For example:

- an ordinary effect whose outcome is unknown is sent again automatically;
- a receipt or result is recorded that no endpoint returned;
- replay dispatches an effect;
- a revoked or missing grant still lets a call reach an adapter;
- opening or replaying a store changes its format.

The [Guarantees and limits](README.md#guarantees-and-limits) section lists what is outside the fault model. Power loss, network filesystems, multiple concurrent writers and an untrusted writer with direct access to the SQLite file are known limits, not vulnerabilities. Since v0.3.0, a new store keeps an [admission log](docs/admission-log.md), so Replay and Open detect an out-of-band edit to its observations and history; a consistent rewrite of the log, a rollback of the whole file and stores without a log remain outside it.

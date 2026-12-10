# Security policy

ALAN is a pre-release library. v0.1.0 is an untagged release candidate, and only the `main` branch receives fixes.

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

The [Guarantees and limits](README.md#guarantees-and-limits) section lists what is outside the fault model. Power loss, network filesystems, multiple concurrent writers and an untrusted writer with direct access to the SQLite file are known limits, not vulnerabilities. Out-of-band edits to stored observations are tracked publicly in [issue 36](https://github.com/Bourne-Intelligence-Group/alan/issues/36).

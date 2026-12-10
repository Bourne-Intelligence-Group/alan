# Contributing

Thank you for looking at ALAN. It is a small project with one maintainer, so issues are the best place to start.

## Issues

Bug reports, questions about the documented guarantees and reproductions are welcome. A failing test or a short program with its store is the most useful form. For security problems, follow [SECURITY.md](SECURITY.md) instead.

## Pull requests

Open an issue before a large change so the design can be agreed first. Small documentation and test fixes can go straight to a pull request.

A change should pass the checks that CI runs. [CLAUDE.md](CLAUDE.md#build-and-test) lists the commands, including `gofmt`, `go vet`, the ordinary and `integration` test suites, `govulncheck`, the license check and the secret scan. Use Go 1.27.4 with CGO enabled.

The same file states the rules a change has to keep:

- An intended public API change must update `runtime/testdata/api-surface.golden` and say so in the pull request.
- Store format numbers are a registry. Never reuse or reinterpret one.
- Never re-send an ordinary effect whose outcome is unknown, never invent a receipt, and never dispatch during replay.
- Files under `docs/evidence/` and `docs/qualification/` are archival and are not edited.
- When behavior changes, update `README.md`, `technical-guide.md` and the relevant `docs/` page in the same pull request.

The research behind ALAN, including the monograph, lives in [alan-research](https://github.com/Bourne-Intelligence-Group/alan-research).

## License

Contributions are accepted under the [Apache License 2.0](LICENSE), the same license as the project.

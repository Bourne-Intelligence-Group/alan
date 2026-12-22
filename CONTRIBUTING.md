# Contributing

Thank you for looking at ALAN. It is a small project with one maintainer, so issues are the best place to start.

Everyone taking part is expected to follow the [code of conduct](CODE_OF_CONDUCT.md).

## Issues

Bug reports, questions about the documented guarantees and reproductions are welcome. If you are trying ALAN for the first time, an [onboarding report](https://github.com/Bourne-Intelligence-Group/alan/issues/new?template=onboarding-report.md) about where you got stuck is just as useful. A failing test or a short program with its store is the most useful form. For security problems, follow [SECURITY.md](SECURITY.md) instead.

## Pull requests

Open an issue before a large change so the design can be agreed first. Small documentation and test fixes can go straight to a pull request.

A change should pass the checks that CI runs. Use Go 1.27.5 with CGO enabled and a C compiler ([requirements](docs/troubleshooting.md)). The ones to run locally:

```sh
gofmt -l $(git ls-files '*.go')      # must print nothing
go build ./... && go vet ./... && go vet -tags integration ./...
go test -count=1 -timeout 30m ./...
go test -count=1 -timeout 30m -tags integration ./...   # crash, continuation and format tests
python3 tools/check_links.py .       # relative Markdown links and anchors
```

CI also runs the race detector on the packages with concurrent code (every package is covered weekly), `govulncheck`, the license check, the secret scan and the packaged-consumer and tutorial checks; [CLAUDE.md](CLAUDE.md#build-and-test) lists those commands with their pinned versions.

The same file states the rules a change has to keep:

- An intended public API change must update `runtime/testdata/api-surface.golden` and say so in the pull request.
- `TestGoCharacterization` fails when the runtime stops reproducing `characterization/go`, a non-normative record of Go's current behavior. Regenerate it only for an intended change and say so in the pull request ([protocol conformance](docs/protocol-conformance.md)).
- Store format numbers are a registry. Never reuse or reinterpret one.
- Never re-send an ordinary effect whose outcome is unknown, never invent a receipt, and never dispatch during replay.
- Files under `docs/evidence/` and `docs/qualification/` are archival and are not edited.
- When behavior changes, update `README.md`, `technical-guide.md` and the relevant `docs/` page in the same pull request.

The research behind ALAN, including the monograph, lives in [alan-research](https://github.com/Bourne-Intelligence-Group/alan-research).

## License

Contributions are accepted under the [Apache License 2.0](LICENSE), the same license as the project.

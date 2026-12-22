# Conformance

This directory holds what this runtime is tested against for [alan-protocol](https://github.com/Bourne-Intelligence-Group/alan-protocol) conformance, and the results.

- `alan-protocol/v0.1.1/` is a verbatim copy of alan-protocol's approved `vectors/v0.1` at protocol version 0.1.1, which the tests use. `PIN.json` names the alan-protocol commit and the SHA-256 of the specification and of every vector file. Do not edit these files. To update them, copy a new protocol version into a new directory and pin it. `v0.1.0/` and `results/go-0.1.0.json` are the earlier copy and its results, kept as recorded.
- `results/go-0.1.1.json` is this runtime's verdict on each vector that drives a store: `pass`, `fail` with the first step that differed, or `unsupported` with the reason. Notes record where the harness had to map around a difference.

`TestProtocolConformance` in `internal/executor` checks the pins, runs every vector and compares the verdicts with the results file. The vectors under `encoding/` need no store: `TestEncodingVectors` in `internal/protocol` runs them, and all of them pass. [Protocol conformance](../docs/protocol-conformance.md#the-conformance-harness) describes how the harness maps the protocol onto this runtime and lists the issues behind each failure.

The files in [`characterization/`](../characterization/README.md) are something else: Go's own behavior, recorded before the protocol existed. They are not conformance evidence.

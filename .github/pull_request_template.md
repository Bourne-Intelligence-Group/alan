## What and why

<!-- What does this change do, and which issue does it address? -->

## Checks

- [ ] The CI checks in [CONTRIBUTING.md](https://github.com/Bourne-Intelligence-Group/alan/blob/main/CONTRIBUTING.md#pull-requests) pass locally.
- [ ] If the public API changed on purpose, `runtime/testdata/api-surface.golden` is updated and the change is described above.
- [ ] If behavior changed, `README.md`, `technical-guide.md` and the relevant `docs/` page are updated.
- [ ] No store format number is reused or reinterpreted, and no effect, receipt or replay rule is weakened.
- [ ] Nothing under `docs/evidence/` or `docs/qualification/` is edited.

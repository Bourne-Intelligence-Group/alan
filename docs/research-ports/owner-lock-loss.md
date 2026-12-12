# Detecting loss of the owner lock

This note records a runtime fix that alan-research has not taken yet. It
comes from the failure-recovery audit finding FR-20261205-2 and sprint ticket
ALN-77, based on runtime main `6b329a16`. The regression case is the
`unlinked-lock` case of
[`stale_owner_test.go`](../../internal/executor/stale_owner_test.go), with
[`ownership_lost_test.go`](../../internal/executor/ownership_lost_test.go)
and `ownership_lost_integration_test.go`.

## Runtime behavior

Two live owners are kept apart only by `flock` on `path + ".lock"`. If that
file is unlinked or replaced while held, a second `Open` locks a different
inode and succeeds. Before this fix, the first owner could reload the renewed
epoch and keep committing, and neither owner saw an error.

The owner now records the lock path it opened. Before every write transaction
commits (`commitExecutionTx`) and before `Run` prepares an adapter or external
call, `checkOwnership` compares the open lock file with an `lstat` of the lock
path. A missing or different file makes the store refuse that write with
`ErrOwnershipLost`, and every later one: the flag is sticky.

This is detection, not exclusion:

- A loss between the check and the commit or call that follows it is seen
  only at the next check.
- An adapter call reserved before the loss can still be sent. Its result can
  no longer be recorded, so the new owner sees an unknown outcome and does
  not re-send it.
- The second owner is not told about the first. Reads are not checked.
- Network filesystems are not refused at `Open`.

## alan-research

`internal/executor/store.go` in alan-research acquires its owner lock the same
way (`acquire`, `O_NOFOLLOW`, `flock`), so the same counterexample applies
there. Porting the check is a separate research change: it changes the
observable result of a two-owner schedule, which research should state in its
own terms before taking the code.

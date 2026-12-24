# Move, copy, back up and restore a store

A store is not only data. It is **one agent's identity and its memory of what it has already asked the outside world to do**. Copying the file copies both. This page says what is safe, what is not, and how to back up and restore.

> - **Never use a provisioned store as a template for another agent.** Call `runtime.Create` (`init`) once for each agent.
> - **Restoring an older store restores older knowledge.** It has forgotten every call made since the backup, and can send them again.
> - **Never copy the database without its WAL.** Committed records, including the record that a call was sent, can be only in the `-wal` file.
> - **ALAN does not detect any of this.** A copied, restored or truncated store opens, runs and replays without an error.

## Why a copy is a problem

`Create` gives a store a random namespace. Every call's `effects.Request.Key` is derived from that namespace and the call's place in the program, and not from its payload. Within a store each request has its own key. In two copies of one store, the same step has the **same key even when its payload differs**.

Suppose a store is provisioned once and copied for Ada and Bob, and the booking service answers a repeated key with its first answer. Ada books seat 1A. Bob asks for 9F, the service recognizes the key and returns Ada's booking, and Bob's run succeeds with seat 1A. Both histories replay cleanly.

ALAN cannot tell a moved store from a copied one: the bytes are the same, and nothing outside the file says which is the original. The owner lock does not help either, because each copy has its own `.lock` file. Knowing that exactly one live copy exists is the operator's job.

| What you do | Identity | Safe to run? |
| --- | --- | --- |
| **Create** again from the same `Provision` | New agent, new keys | Yes. This is how to make many agents from one program. |
| **Move**: the owner has stopped, and the old files are gone or will never be opened again | The same agent | Yes |
| **Clone**: two files that are both opened for running | One agent running twice, with shared keys | No |
| **Back up**: a copy that is only kept, or read with `InspectExecution`, `status` and `Replay` | A record of the same agent at one moment | Reading is safe. Do not run it. |
| **Restore**: a backup takes the place of a store that ran on | The same agent, with its later memory gone | Only after the [checks below](#restore) |

## Which files

| File | Copy it? |
| --- | --- |
| `agent.sqlite` | Yes |
| `agent.sqlite-wal` | **Yes, whenever it exists.** It holds commits that are not in the database file yet. A crash or `SIGKILL` leaves it behind. After every process has closed the store cleanly it is gone, and the database file is complete. |
| `agent.sqlite-shm` | No. SQLite rebuilds it. |
| `agent.sqlite.lock` | No. It holds no data. Do not delete it while any process may have the store open: that lets a [second owner](../README.md#guarantees-and-limits) in. |

Never delete a `-wal` file to "clean up" after a crash, and never copy files with a tool that may take the database and the WAL at different moments while an owner is running.

## Back up

**With the owner stopped**, copy the database and, if it exists, the WAL, together:

```sh
cp agent.sqlite backup.sqlite
if [ -e agent.sqlite-wal ]; then cp agent.sqlite-wal backup.sqlite-wal; fi
```

Nothing may open the store between the two copies. The WAL must keep the database's name plus `-wal`.

**While the owner is running**, use SQLite's online backup, which reads one consistent state through the WAL and writes a single file. It also works on what a crash left behind:

```sh
sqlite3 -readonly agent.sqlite ".backup backup.sqlite"
```

Python's `sqlite3.Connection.backup` and the `Backup` method of [`go-sqlite3`](https://github.com/mattn/go-sqlite3) use the same SQLite interface. `VACUUM INTO` is not a substitute: the file it writes is not in WAL mode, and `Open` refuses it.

A backup taken during a call contains the fact that the call was sent, so the copy reports it as unresolved and does not send it again. A backup taken a moment earlier does not contain it.

Then check the backup, and write down when it was taken and which program version made it:

```sh
sqlite3 -readonly backup.sqlite "PRAGMA integrity_check"
./myapp replay backup.sqlite
./myapp status backup.sqlite
```

`replay` proves that the backup is internally consistent. It cannot prove that the backup is recent.

## Restore

**First decide whether to restore at all.** If the original files still exist, including the WAL, use them: after a crash they are the most recent record and need no repair. A backup is for when they are lost.

A restored store knows nothing of what happened after the backup. When it runs, it can:

- send again a call that was sent after the backup, under the same key;
- use that same key for a **different** payload, if its next input differs;
- accept again an input it had already processed;
- wait for, or report as unresolved, a call whose result had arrived.

A provider that honors the key may absorb the first of these. Nothing absorbs the second.

1. **Stop the old owner for good**, on every host. Move its files away, WAL included, and keep them.
2. **Put the backup in place** under a path with no leftover `-wal`, `-shm` or `-journal` file. A WAL that belongs to another database file must never sit beside it. If the backup has its own WAL, restore both.
3. **Read it without running it**: `replay`, then `status`. Neither calls an adapter. Do not use `run`, and do not call `runtime.Open`, yet.
4. **Find out what happened since the backup**, from the providers' records, your logs and the queue that feeds the store. Look for every call the agent could have made, not only for those the backup lists.
5. **Then choose:**
   - *Nothing was sent or admitted since the backup.* The backup is current. Run it.
   - *Something was, or you cannot tell.* Do not run the backup. Keep it as a record, create a **new store**, and admit only the work you have established is still to be done. A new store has new keys, so the provider will not recognize a repeat of an old request: what you admit is your decision, not something ALAN can check.

Finding no trace of a call does not always mean it never happened. It may still be in a queue, or the lookup may be out of date. [Writing an adapter](writing-adapters.md#a-negative-lookup-is-not-proof) has more on this.

A store that exchanges messages with other ALAN stores must not be restored to an earlier state after it has [answered for a key](tool-loop.md#settling-a-send-between-two-stores): the other store may already rely on the answer.

## Move to another host or path

1. Stop the owner, and wait until its process has exited.
2. Copy the database and any WAL as in [Back up](#back-up), or rename them on the same filesystem.
3. Run `replay` on the new path.
4. Make sure the old files cannot be opened again: remove the old schedule or service, and rename or archive the files.
5. Run it at the new path, on a local filesystem.

Step 4 is what makes this a move and not a clone.

## What ALAN checks, and what it does not

| | |
| --- | --- |
| Checked | One owner for each store path on one host. Internal consistency on `Open` and `Replay`. In a store with an [admission log](admission-log.md), edits to its history. |
| Not detected | A clone. A rollback to an earlier copy. A missing WAL. Anything about the outside world. |

Backups of a store made before an upgrade of ALAN itself: [compatibility policy](releases/compatibility.md).

The behavior on this page is tested in [`runtime/store_copy_test.go`](../runtime/store_copy_test.go): copies during a call with and without the WAL, online backup, `VACUUM INTO`, a moved store, two copies of one template, and a restored backup.

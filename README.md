# devq

One keeper per physical test device. Agents never touch a device: they queue a ready-to-run request with the `devq` command, and the device's keeper runs it and returns the result.

Source, tests and executable releases live in this public repository. Queue records, request attachments and results stay private. Never upload operational files or logs to public issues or workflows.

## Install

Before the first installation or migration from a legacy build, supply private settings with the IPs for firestick, tcl and redmi, and the Redmi serial. Preserve the other devices, models and watcher settings. Use private IPv4 or a tailnet address. On updates these values stay in the local devices.json file. Never commit this file. The examples below use fictitious values.

```json
{"devices":{"firestick":{"ip":"10.0.0.2"},"redmi":{"ip":"100.64.0.3","serial":"EXAMPLE123"},"tcl":{"ip":"10.0.0.4"}}}
```

Follow the [staged rollout and reversal checklist](ROLLOUT.md). The public `YgorPerez/devq` release contains only executables and their hashes. Verify the approved executable before use. Coordinate the private migration script locally and never publish it. Back up each host first. For missing device entries only, pass local JSON containing just the missing entries under `devices` to `devq install --settings -` on stdin. Preserve existing settings and the backup. Keep the queue branch and the `files` release in private `YgorPerez/device-queue`. Never publish local configuration. For an existing host, preserve its role and settings. The options below describe initial provisioning.

| Role | What it gets |
| --- | --- |
| `primary` | `devq`, the guard in front of every adb, the watcher |
| `standby` | the same, and `--standby-for` names the primary as its own `devq doctor` does |
| `requester` | `devq`, and the guard if there is an adb |

`--settings` is a file with `keepers` and `owner_thread`, as in `watch.json` below, or `-` for stdin. On the machine that publishes Finder it has `release` too, see [Releases](#releases). Delete that file afterwards: the threads are secrets. The file can also give or correct what the guard knows of a device, on a requester too, where it can hold nothing else:

```json
{"devices": {"tcl": {"serial": "<ro.serialno>", "model": "<ro.product.model>"}}}
```

`doctor --devices` compares both with the device and prints this text when they differ. They are kept in `devices.json`. `t3` and `t3_base` are found by themselves, or go in the same file. `--adb` names an adb that is neither on PATH nor in the SDK, and can be repeated.

For the second Fire Stick set `devices.firestick2.ip` to its private IPv4 address without a port, plus its own serial and model on all three machines. Add a separate `firestick2` keeper on the primary and standby. Upgrade all machines before submitting `tv` or `firetv` requests. See `devq help request` for shared and pinned tests.

**Update:** after the backup and migration checks, run the verified binary with `install` without any options. The role and settings stay. New programs take the old ones' names while those still run: an open session, a running `adb`, a release and their tests go on undisturbed. The watcher ends after its pass and a new one starts. Run `install` again after you change `watch.json`. If a stage fails, stop and follow the reversal checklist.

**PATH:** `devq` goes to `~/.local/bin`. On Windows that folder is added to the user's PATH if it is missing, which programs see after the next sign-in. A T3 server whose PATH is fixed in a script keeps that PATH: use `--bin` with a folder that is already on it. The guard's refusal and the message to a keeper give the full path wherever the name alone does not work or cannot be checked.

**Autostart:** the task `devq-watch` in the Task Scheduler, or the user's systemd service `devq-watch`. It starts when you sign in, without a window, and again after at most 5 minutes when it ends. On Linux the service keeps the PATH of the shell that ran `install`, so run it from one that finds `gh`, `git` and `tailscale`.

```sh
devq doctor             # each problem with its fix; exit code 1 when there is one
devq doctor --devices   # also contacts the devices of this machine's keepers, unless a request runs there or the Owner has them
devq doctor --rebuild   # replaces a damaged local copy of the queue
devq uninstall          # refuses while a session is open or a release runs; keeps results and adb-keys, and names them
```

`doctor` changes nothing, sends no messages and shows no thread IDs. Compare the installed build, role and adb guard coverage on each machine. A requester needs no watcher. On a primary or standby, check that T3 can wake each keeper in a fresh session. The reported model and effort may differ across keepers. On Windows the scheduled task must start hidden with `conhost --headless`.

The standby reports whether it is waiting or serving. A serving watcher reports its last sign of life. For running requests held here, the doctor shows the lease deadline and the last renewal that extended it, in UTC. A new claim has no known renewal. If the local queue is behind, wait for the next watcher pass and check again. Run the doctor from an agent of each T3 server on the machine, because each has its own PATH.

## Use

For cross-project instructions, see [client integration](ROLLOUT.md#client-integration). Keep all four devices behind the guard on every client.

`devq help request` tells an agent how to write a request, with an example of each kind. `devq help keeper` is the keeper's playbook. Both texts are in `internal/command/help`; a test submits each example.

```sh
devq submit request.json     # or - for stdin; prints the id, or lists all that is missing
devq wait 7                  # ends when request 7 closes and prints it as JSON
devq list                    # the open requests in the order they run, and why; --all, --device tcl, --json
devq show 7
devq cancel 7                # unless it is running
```

```json
{
  "device": "tcl",
  "requester": "filmes, ticket 12, first server",
  "purpose": "time to first frame",
  "build": {"apk_sha256": "<64 hex digits>"},
  "setup": "finder signed in",
  "steps": ["open the app", "play the first video"],
  "measure": ["milliseconds to first frame"],
  "minutes": 15
}
```

`apps` lists the packages the test opens, such as `["com.example.app"]`: any other app in front spoils the run. With `"quiet": true` only the physical input monitor stays active during the run.

`build` may be `{"page": "https://..."}` or `{"installed": true}` instead, and `script` may replace `steps`. Optional: `second_device`, `unbroken`, `urgency` (`owner`, `urgent` or `normal`) with `urgency_reason`, `follows`, and `release_commit` with `release_lock` and `release_notes`.

### Files

```sh
devq submit request.json --file app.apk --file steps.zip   # build may be left out: it is the APK
devq fetch 7                                               # the result's recordings and logs; prints their paths
```

`script` begins with the name of an attached script, or of one inside an attached `.zip`; otherwise `submit` refuses it. An APK, a script or a `.zip` of scripts goes to GitHub, once per content, and is deleted when no open request uses it. `submit` refuses a request whose `apk_sha256` is neither attached nor brought by another open request. Recordings and logs never go there: `submit` refuses them. They stay on the machine that ran the test, or that block of it, travel with Taildrop and are kept for a week after `fetch` has them. The queue calls them `file-1.mp4`, `file-2.txt`, never by their own names.

`fetch` waits two minutes for the files (`--limit`), then names those still missing and the machine that has each. Run it again after that, on any of the owner's machines. It takes only its own files out of Tailscale's inbox or the Downloads folder.

### Keepers

### Waits and measurements

`devq wait 7 8` polls once per interval for all IDs, waits through publication and prints a JSON array in argument order. Duplicate IDs count once. One distinct ID keeps the original object output. The first nonzero outcome in that order sets the exit code. A limit reached with work outstanding returns 13. Shared and streaming waits retry initial and subsequent outages for up to 30 minutes per outage. A plain single wait still returns 3 on initial failure.

`devq history 7 8` prints a JSON array of retained transitions. `devq wait 7 8 --events` streams one JSON object per line through settlement. Both accept `--after <cursor>` to resume after the last processed event for the same IDs. Save the cursor only after processing each record. On an expired or unknown cursor, read the 30-day history again and check `devq show` for durable results. Older clients may leave gaps in history.

`--notify <requester-thread>` enables streaming and T3 notices on a machine with watcher settings. Use one requester per set of IDs. The waiter sends actionable changes to that requester first and escalates unverified restoration and failed publication to the Owner. Start before release and restart the waiter with the same flag if interrupted. The queue holds opaque receipts by transition and role. A definite refusal can be retried. If a send loses its acknowledgement, check T3 and use history to reconcile the pending notice. Automatic delivery stops at that notice to avoid repeating it.

Keepers can use `devq next --device tcl --retry <pause-cursor>` to claim only if the first scheduled request still has the same pause and its saved progress names a nonempty `next` step. The normal lease, batch and machine rules apply. The keeper verifies completed work and resumes at that step. This command never runs a script or publishes.

`devq explain 7` prints the current stage, reason, request age in seconds, last evidence timestamp, responsible role, next step and uncertainty. The same fields appear under `wait` in `show` and `list --json`. `devq show 7 --raw` omits the computed fields for consumers of the stored request format. Age runs from submission to completion or current time while pending. A forecast can change as work arrives.

`devq metrics` reports per-target counts and nearest-rank p50 and p90 seconds from submission to the first observed claim and measurement. Each distribution gives its sample size and uses null when empty. Open requests count separately, including older work. Missing measurements count closed requests without a retained measurement. A failed test and a returned request have separate counts. Pools move to the assigned hardware on claim. Paired targets use both names. Stage and reason totals count request-seconds between observed transitions, including ongoing stages. Concurrent requests can overlap. Older clients may leave gaps. See `devq help keeper` for stage reporting.

`reserved_request_seconds` counts each claimed request until release, pause or completion, including unstarted batch members. Compare it with `stage_seconds.measurement`, which counts only intervals the keeper marked as measurement. Two requests reserved together for 73 minutes contribute 8,760 request-seconds, even if only one measured for 3,600 seconds.

`devq metrics --events` includes operational codes and opaque request IDs. The active window excludes events at least 30 days old. Queue writes prune the separate metrics file. Existing Git history and operational requests remain intact. Keep the queue repository private.

Compare cohorts with `devq metrics --compare-days 7`. See [collection and interpretation](ROLLOUT.md#measurement) for denominators and limits. Before any downgrade run `devq rollback-check` with the current binary.

A keeper works like this:

```sh
devq next --device tcl                      # claims a batch: {"lease_until", "pause_at", "requests": [...]}
devq renew 7                                # before each request and now and then: extends the lease, prints pause_at
devq session open 7                         # the device to yourself; see The session
devq download 7                             # the files that came with it, checked; prints their paths
devq pause 7 --progress progress.json       # at pause_at: ends the block; --left 20 corrects the estimate, --send run.mp4 keeps its files
devq finish 7 done --result result.json     # or failed or returned, with --reason; --send run.mp4 --send log.txt adds files
devq send                                   # sends again what could not be sent
```

`pause_at` is there while others wait and the request is not an unbroken run, and for every request whose device the Owner took with `devq guard off`; `pause_why` says which. The progress replaces the earlier one and comes back from `next`. `pause` also puts back the rest of the batch; `pause 7 --unstarted` puts back a request that did not start.

`finish` closes the request even when the requester's machine is offline. The watcher then runs `devq send` until the files are delivered. The files of a paused block wait on the machine that ran it, and go out when the request closes. `devq clean` deletes files on GitHub that an interrupted command left.

### The session

The watcher checks the configured hardware identity before waking a keeper. A session checks it again before locking the device. Where no serial is configured, only the model can be checked.

A keeper reaches its device only inside a session:

```sh
devq in-use tcl                             # before next: 0 free, 5 a person uses it; prints why
devq next --device tcl
devq session open 7                         # both devices of a two-device request; --app adds a package
devq session begin 7
devq session exec tcl -- adb install app.apk
devq session exec tcl -- agent-device snapshot
devq session end 7                          # exit code 8 when the run is spoiled, with the time and what was seen
devq session close tcl                      # before you finish the last request of the batch
```

- **Tools.** `exec` runs a command with an adb server and an agent-device daemon that hold only that device. `session env tcl` prints the same variables for `sh` or `powershell`. Name the other device of a two-device request to reach that one.
- **Length.** A hidden process holds the session. It ends with the lease, which `renew` extends, or when the connection drops; `status`, `end` and `close` then say why. If the process or the machine dies, the device lets go within 15 seconds.
- **Changes.** Make them through `session set tcl global <key> <value>`, `session clear tcl <package>` and, for all else, `session did tcl "the screen size" --undo "wm size reset"` before the change. `close` puts them back, last one first, stops the test's apps and our processes, and lists what it could not do in `not_put_back` and `left_running`. The device keeps the way back too, and takes it by itself when nobody says goodbye.
- **Key.** A device that knows another adb key than the user's own needs that key in the folder `adb-keys` beside the guard's files.

**In use** means a call, an app playing sound, an app in front, or a touch in the last 2 minutes that was not a session's own. An unreadable screen or last touch counts as in use. An app in front that does nothing stops counting 30 minutes after the last touch. That takes 4 hours if it has something paused and is not one of the test's own apps, if it keeps the screen on, may show TV or HDMI or says it plays without sound, or if the front app or the playback cannot be read. `in-use` does not look at a device that a request runs on, because its connection would spoil that run.

**Spoiled** means another app in front or playing, a call, a mirror (scrcpy), a second adb client, or a session that ended during the run. A run whose watch did not start, broke off or got no answer for 20 seconds is spoiled too, because nobody knows what it missed.

What the watch costs the device:

| When | What runs on it |
| --- | --- |
| `begin`, `end`, `open`, `close` | six `dumpsys` and one `ps`, outside the run |
| a normal run | one `logcat` that wakes for the lines of the events log, and one `grep` of `/proc/net/tcp` every 10 seconds |
| a quiet run | physical input monitoring only, `end` reads from the events log which apps came to the front, so only a client or a mirror that came and went is missed |
| always | one short line over the network every 5 seconds and its answer, which keep the lock |

These costs are not measured yet. Use a quiet run where a few milliseconds matter.

### The watcher

```sh
devq watch                                  # runs until it is stopped; one per machine; install starts it
```

It looks at the queue every 30 seconds and wakes a keeper, a T3 thread with a fresh session, when its device has work, nobody runs a request there, no person uses it and it can be reached. An empty queue costs no model call. The message is always the same: the device, and to follow the playbook that `devq help keeper` prints.

`devq install` writes the settings to `watch.json`, in `%LOCALAPPDATA%\devq` or `~/.config/devq`, and the watcher reads them when it starts. The threads are secrets, and nothing prints them:

```json
{
  "t3": "C:\\Users\\me\\.t3\\bin\\t3.cmd",
  "t3_base": "C:\\Users\\me\\.t3",
  "keepers": {"tcl": "<thread id>", "redmi": "<thread id>"},
  "owner_thread": "<thread id>",
  "standby_for": "WIN"
}
```

`standby_for` is only on the standby. `watch.log` beside it says what happened and why, and `watch-state.json` is what a restarted watcher goes on with.

- **Once per batch.** A wake is noted before it is sent. A keeper that claims nothing within 10 minutes is woken once more, then the Owner hears of it and it is woken once an hour.
- **Interrupted.** 3 minutes after a lease ends without a renewal, the batch goes back to the front and its keeper is woken once more. If that lease ends too, the Owner hears of it.
- **Sign of life.** Every 3 minutes the primary replaces one commit at `refs/devq/watch/<machine>`, outside the branches and without history: 20 small pushes an hour. A standby does so only while it serves.
- **Takeover.** The standby serves every device after it has itself watched the primary's sign stand still for 10 minutes. When a new sign appears it wakes nobody, and its keepers' `next` gives nothing, so it hands back at the end of the block.
- **Leases of a primary that is gone** do not count. The standby asks the device for its lock. If the lock is free, the interrupted request goes back to the front and the standby runs it. If the primary's session still holds it, because only its network is gone, the standby changes nothing and asks again every 5 minutes. The question does not spoil the primary's run.
- **A keeper that cannot be woken** moves its device alone. When T3 on the primary has refused its wakes for 10 minutes while work waits, or it was woken twice for nothing, the primary's sign names the device and the standby serves it. The primary keeps trying: with every look when T3 refused, once an hour when the keeper was silent. The device returns when a wake is accepted, or when the silent keeper finishes a block. If the primary cannot send the alert either, the standby does.
- **Too late.** When another machine took a request over, `finish` and `pause` of the first keeper are refused, and what it handed in is kept for a week in the folder `refused/<id>`, which the message names.
- **Time.** Only time between two successful looks at the queue counts, by this machine's own stopwatch. Sleep, a restart or a lost network count for nothing. A lease given by another machine is read with that machine's clock, as its last sign showed it.
- **Out of reach.** A request that needs a device this machine cannot reach is skipped without a pass, and `list` says so. The watcher retries after 1, 2, 4 and then 5 minutes while work waits. It saves the deadline and one incident per device across restarts. A standby taking over checks its own routes and verifies the device lock before waking a keeper.
- **Connection evidence.** `explain`, `show` and `list --json` report `incident`, `failure`, `last_check` and `next_retry` from the serving watcher's latest sign. A connection failure can be `route`, `authorization`, `identity`, `service` or `stale_client`. An expired lease reports `lease`. Check the configured serial and model on an identity failure. A successful reconnect alone cannot confirm restoration.
- **The guard.** Each pass looks at the guarded adb files. After an SDK update it puts the guard back, with the new program behind it, and logs it.
- **The Owner's turn.** While `devq guard off` holds a device, no keeper is woken for it and nobody who waits counts as passed over.
- **Prolonged outages** reach subscribed requesters through `wait --notify` first. Keep the waiter running. The primary allows five minutes of watched time for requester receipts after a 30-minute outage, then escalates device access problems even if the waiter has stopped. Local service and stale client failures stay with subscribed requesters and keepers. Without a subscription the primary retains direct Owner alerts. After a crash or uncertain acknowledgement, inspect T3 and notify the Owner manually only if the alert is absent.
- **Alerts** go to `owner_thread`, once per problem: a keeper that failed twice, a thread that refuses messages for 10 minutes, T3 on the primary taking no message at all (from the standby), a needed device out of reach for 30 minutes (primary only), a device that the watcher cannot look at for 30 minutes, a guard that cannot be put back for 5 minutes, results that cannot be sent for an hour, `devq release` failing for an hour, a release that no machine took for 2 hours (primary only), a request nobody can read (primary only), and a queue out of reach for 2 hours (primary only).

### Releases

A request with `release_commit` asks to publish Finder. Its keeper finishes it with `done --release` when every device test in it passed; without `--release`, `done` is refused. `devq wait` then ends after the release.

Only the machine with these settings in its `watch.json` makes releases, whichever machine serves the devices:

```json
"release": {
  "checkout": "/srv/filmes",
  "command": ["node", "frontend/scripts/finder-release.ts"]
}
```

Its watcher runs `devq release`, a process of its own, for what waits:

- **Checks.** The commit must be on `master` of the checkout's origin, and the release lock must belong to `release_lock`. The requester takes the lock before the version goes up on `master`, because the release command gives it to nobody afterwards. If a check says no, the release is refused. If a check cannot be made, the release waits and is tried again every 5 minutes.
- **Once.** The queue notes the start before `publish <commit> <lock>` runs, and nothing starts it again. If the process died, the next one asks the command's `status` what is published.
- **Release notices** go through the subscribed waiter when present. Legacy requests keep the direct Owner message. The Owner also hears of a release no machine took for 2 hours.
- **Its output** stays on the machine, in `release-<id>.log` beside `watch.json`. The queue gets only fixed texts and version codes.
- **The lock** stays held when a release was refused or failed, or when the request closed without one. Fix the cause on `master` under the same version, and submit again with the same `release_lock`. To give up, take the version back on `master` first and then unlock.

Name `node` itself in `command`, since `devq` can end only the program it started. A restart of the watcher does not end a release: the systemd service has `KillMode=process`, and `install` asks the watcher to end instead of stopping the task or service.

### Order

1. A request whose block was interrupted. It goes on with its own batch only, and passes nobody over.
2. A request that was passed over twice, by arrival.
3. `owner`, then `urgent`, then `normal`.
4. Within the same urgency, a paused request and an unbroken run over 30 minutes let the others go first.
5. Arrival.

- **Batch:** requests with the same build, setup and devices join the first one. While others wait, the batch must fit in 30 minutes. Renew the current ID at 30 minutes from claim and at safe boundaries thereafter. If competition arrives even after the deadline, `renew` and `finish` put unstarted members back. Check `released` on renewal and skip those IDs. With `pause_due`, checkpoint at the next safe boundary before starting another run. Human use always takes priority, even during an unbroken measurement.
- **Passed over:** a block started on one of the request's devices without it, and held a request that arrived later or ranks behind it. It counts once per block.
- **Two devices:** both are claimed in one write, by the TCL's keeper if the TCL takes part, otherwise by the first device's. After two passes or ten minutes of waiting, protect the pair. Once preflight is enabled, a pausable single may fill the gap only within a reliable forecast and restoration margin.

| Exit code | Meaning |
| --- | --- |
| 0 | it worked; for `wait`, the request is done |
| 1 | it failed or was refused, and stderr says why |
| 2 | the command line or the request is unusable |
| 3 | the queue or its files on GitHub cannot be reached |
| 4 | `next` has nothing to run now, its device is in the Owner's hands, or the standby is not serving; `send` has files left for offline machines only; another `release` runs here |
| 5 | a person uses the device, or the Owner took it with `guard off` |
| 6 | another session has the device |
| 7 | the device cannot be reached |
| 8 | `session begin` and `end`: the run is spoiled |
| 10, 11, 12, 13 | `wait`: failed, returned, cancelled, `--limit` passed; `fetch` uses 13 too |
| 14 | `wait`: the tests passed, but the release was refused or did not reach both channels |

`session exec` ends with the exit code of the program it ran.

### The guard

```sh
devq guard install [adb file]...   # without files: every adb on PATH and in the SDK
devq guard status                  # exits 1 and names each adb without a guard
devq guard repair                  # puts the guard back now; the watcher does it by itself
devq guard uninstall [adb file]... # puts the original back
devq guard off tcl --for 30m       # for the Owner; at most 12h, an hour by default; also holds the keepers off
devq guard on tcl
```

`devq` takes the place of `adb` and keeps the real program beside it as `adb-devq-real`. A call that would reach a kept device is refused with exit code 1, and so is any call to the port of a keeper's own adb server. Every other call becomes the real program. `install`, `repair` and `uninstall` can be stopped at any moment and repeated: `adb` changes by one rename, after the new file has shown that it works.

An SDK update puts the original back. The watcher notices that in its next pass. A requester has no watcher, so there the next `devq` command does it.

`guard off` lifts the guard on this machine only, and holds the keepers off the device on every machine until the time is over or somebody runs `guard on`. A session that is open is told to pause at its next `renew`, `begin` or `end`. Without the queue the guard still comes off, and the command says that the keepers were not told.

Limits:

- A call with `ADB_MDNS_AUTO_CONNECT` unset gets `0`, or the ordinary adb server would reconnect a paired phone by itself. Other paired wireless devices then need `adb connect`.
- A kept phone at an address nobody knew before is recognised by its serial in what it announces, or by its model. If it announces nothing, `connect` gets through and the commands after it are refused.
- `adb wait-for-device <command>` with nothing connected passes, whichever device comes.
- Programs that talk to the adb server or to a device without `adb` are not seen.

`DEVQ_SESSION=tcl` lets a program reach the TCL and no other kept device. Only a keeper session sets it, for what it starts.

`devq` signs in to GitHub as the queue's account through `gh auth token --user`, whichever account is active. That account must be signed in to `gh` once on each machine.

## Work on it

The queue is the branch `queue` of the private operations repository, one JSON file per request. `internal/store` reads and writes it, `internal/request` holds the format and the states, `internal/order` chooses the next batch and forecasts the order, `internal/device` lists the devices, `internal/guard` stands in for adb, `internal/session` holds a device for its keeper, `internal/autostart` has the system start the watcher, `internal/userpath` changes PATH on Windows, `internal/t3` sends messages to T3 threads, `internal/assets` keeps builds on GitHub, `internal/taildrop` moves results between machines, `internal/files` saves what arrives, `internal/dirs` names the folders of this user's devq, `internal/clock` tells the time, `internal/filelock` keeps two devq processes from the same files, `internal/proc` starts programs without a window, `internal/seam` holds the switches of the tests, `internal/command` has the commands and the watcher. `internal/devqtest` runs the built program against a bare remote, fake `adb`, `gh`, `git`, `schtasks`, `systemctl`, `t3`, `tailscale` and GitHub files, and a fixed clock.

Run `go vet ./...`, `go vet -tags devqtest ./...` and `go test ./...`.

The tests build `devq` with the tag `devqtest`. Only that build knows these variables, and one that it cannot read ends it with exit code 2:

| Variable | What it replaces |
| --- | --- |
| `DEVQ_REMOTE`, `DEVQ_GITHUB_API` | the queue's repository, and the one that holds files |
| `DEVQ_HOME` | the folder of everything devq keeps on this machine |
| `DEVQ_MACHINE` | the machine's name |
| `DEVQ_NOW` | the time; with `@file` it is in that file, and a sleeping watcher goes on when a test moves it |
| `DEVQ_ENV_KEY` | the registry key of the user's variables |
| `DEVQ_PORT_SHIFT` | the keepers' ports, moved by this much |
| `DEVQ_LOOK_EVERY`, `DEVQ_LOOK_LIMIT` | how often a run is looked at, and how long an answer may take |
| `DEVQ_GUARD_STOP` | ends a guard command after that many changes on disk, as a crash would |
| `DEVQ_REFUSE_JOBS` | what an older Windows refuses: `at-start` to start a program inside a job, `all` any job |

Every build knows `DEVQ_INBOX`, the folder that Taildrop fills, and `DEVQ_TAILSCALE_SOCKET`, the socket of the Tailscale service. The machine's name must be its name on the tailnet, which `install` sees to.

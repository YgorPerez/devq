# Queue a test on a kept device

The TCL TV (`tcl`), the Redmi phone (`redmi`) and both Fire Sticks (`firestick` and `firestick2`) each have a keeper, an agent that is the only one to use them. You write down the whole test, the keeper runs it, and you get the result. It works the same from any project, machine or T3 server.

```sh
devq submit test.json --file app.apk    # prints the id, or everything that is missing
devq wait 7                             # run it in the background; it ends when request 7 closes, and prints it
devq fetch 7                            # its recordings and logs
```

`wait` ends with 0 done, 10 failed, 11 returned, 12 cancelled, 13 `--limit` passed, 14 tested but not published. A returned request says what to change: correct it and submit it again. `devq list` shows your place and `devq cancel 7` withdraws a request.

## Choose a TV

Use `"device": "tv"` for navigation, focus and playback tests that any TV can run. Use `"device": "firetv"` for either Fire Stick. The first compatible keeper to claim the request runs it once. Write steps that work on every eligible device. Use the device in the claimed request for session commands.

Use a physical name for comparisons against a baseline, model-specific behavior, Chromecast on `tcl`, and any request with `second_device`. Existing physical targets stay pinned. Once claimed, a shared request records the physical `device` and the original `pool`. Resumed measurements stay on the same hardware. Use `devq list --device tv` or `devq list --device firetv` to see a pool.

## Write it for someone who knows nothing of your ticket

- **`steps`**: each action, and what should be seen. The keeper does no more than they say and cannot ask you. `script` replaces them with the name of an attached script and its arguments; a script inside an attached `.zip` has its path there as its name.
- **`measure`**: each number or fact you want back. Say how often to repeat and what counts as passed.
- **`setup`**: a short key for the state the device must be in. Requests with the same build, key and devices run together, so use the same words every time.
- **`apps`**: every package the test opens. Another app in front spoils the run.
- **`minutes`**: your estimate on the device. While others wait, a request runs in blocks of 30 minutes. `"unbroken": true` prevents that, and may make it wait longer.
- **`quiet`**: nothing looks at the device during the run. Use it where milliseconds count. It can miss a screen mirror that comes and goes.
- **`urgency`**: `normal` unless you say otherwise. `owner` is for what the Owner asked for directly and `urgent` for a fix that people wait for; both need `urgency_reason`.
- **The build**: `--file app.apk` is enough. Without an APK, use `"build": {"installed": true}` or `{"page": "https://..."}`.

The keeper changes settings, erases app data and puts back what it can, without asking. Finder runs signed in and without sound. A request is for a test only: whatever else it asks for comes back undone.

Requests are kept on GitHub. Leave out titles, account names, codes, keys and real recording names, and write "the first film of the list".

## A check

```json
{
  "device": "firestick",
  "requester": "filmes, ticket 4962, first server",
  "purpose": "the details page keeps the focus when you come back from the player",
  "setup": "finder debug, signed in",
  "apps": ["cloud.temestudo.finder.debug"],
  "steps": [
    "install the APK and open the app on the home screen",
    "open the first film of the first row; its details appear with the focus on the play button",
    "press OK and wait until the picture moves",
    "press BACK once; the details come back"
  ],
  "measure": [
    "where the focus is after BACK; passed if it is on the play button",
    "a screenshot after the last step"
  ],
  "minutes": 5
}
```

```sh
devq submit check.json --file app.apk
```

## A measurement

```json
{
  "device": "redmi",
  "requester": "filmes, ticket 4425, first server",
  "purpose": "whether a cold start of the new build is under one second",
  "setup": "finder debug, signed in, animations at normal speed",
  "apps": ["cloud.temestudo.finder.debug"],
  "steps": [
    "install the APK, open the app once, wait 30 seconds and force-stop it",
    "start it with: am start -W -n cloud.temestudo.finder.debug/cloud.temestudo.finder.MainActivity",
    "wait 10 seconds, force-stop it and wait 5 seconds",
    "repeat the last two steps until there are 20 starts"
  ],
  "measure": [
    "TotalTime of each of the 20 starts in milliseconds, in order, and their median",
    "the temperature of the battery before and after"
  ],
  "minutes": 12,
  "quiet": true,
  "unbroken": true
}
```

```sh
devq submit measurement.json --file app.apk
```

## Trial and error

Send one build at a time and name the request it follows. Do not ask for the device "for a while": prepare the next build while the queue runs, and submit it when the result is there.

```json
{
  "device": "redmi",
  "requester": "filmes, ticket 4425, first server",
  "purpose": "second attempt: the list is now created after the first frame",
  "follows": 2,
  "setup": "finder debug, signed in, animations at normal speed",
  "apps": ["cloud.temestudo.finder.debug"],
  "steps": [
    "the same steps as request 2: install, open once, force-stop, then 20 starts with am start -W, 10 seconds open and 5 seconds closed",
    "after the last start, scroll the home screen to its end and back"
  ],
  "measure": [
    "TotalTime of each of the 20 starts in milliseconds, in order, and their median",
    "whether a row stays empty for more than a second while scrolling",
    "logcat of the app from the last start, as a file"
  ],
  "minutes": 15,
  "quiet": true
}
```

```sh
devq submit second.json --file app.apk
```

## Two devices

One keeper holds both. Say in each step which device acts.

```json
{
  "device": "redmi",
  "second_device": "tcl",
  "requester": "filmes, ticket 4616, second server",
  "purpose": "the phone goes on controlling the TV after its screen was off",
  "setup": "finder on both, signed in, same network",
  "build": {"installed": true},
  "apps": ["cloud.temestudo.finder"],
  "steps": [
    "redmi: open the first film of the list and send it to the TCL",
    "tcl: wait until the picture moves",
    "redmi: turn the screen off for 2 minutes, turn it on and unlock it",
    "redmi: press pause in the remote of the app",
    "tcl: see whether the film stops"
  ],
  "measure": [
    "seconds from the pause on the phone to the still picture on the TV; passed if under 2",
    "a recording of the TV from the pause on, as a file"
  ],
  "minutes": 10
}
```

```sh
devq submit two.json
```

## A release

Ask for one only when your ticket is to publish Finder. Once every device test in the request has passed, BUILD-PC publishes that commit to `teste` and then to `estavel`, and the Owner hears of it. First, in the filmes checkout on BUILD-PC:

1. Take the release lock under a name of your own: `pnpm finder:release lock "ticket 4806"`. It prints the version to use.
2. Merge that version to `master`.

`release_commit` is the full commit on `master`, `release_lock` that name, and `release_notes` what is new, in Portuguese, for the people who use the app. The APK must be built from that commit. `wait` ends after the release. If the request closes without a release, the lock is still yours and the version is on `master`. Fix the cause on `master` under the same version, build again, and submit a new request with the same `release_lock`. To give up, take the version back on `master` first and only then run `pnpm finder:release unlock "ticket 4806"`.

```json
{
  "device": "tcl",
  "requester": "filmes, ticket 4806, first server",
  "purpose": "the last check of 1.2.0-beta.66 before it is published",
  "setup": "finder release candidate, signed in",
  "apps": ["cloud.temestudo.finder.debug"],
  "steps": [
    "install the APK and open the app; the home screen appears",
    "open the first film of the list and play it for one minute",
    "press BACK until the home screen is there again",
    "open the settings and read the version"
  ],
  "measure": [
    "passed if the film plays without a stop, the app never closes and the version is 1.2.0-beta.66"
  ],
  "minutes": 8,
  "release_commit": "db94c3cdf0a1b2c3d4e5f60718293a4b5c6d7e8f",
  "release_lock": "ticket 4806",
  "release_notes": ["A TV volta para o filme certo depois do player."]
}
```

```sh
devq submit release.json --file app.apk
```

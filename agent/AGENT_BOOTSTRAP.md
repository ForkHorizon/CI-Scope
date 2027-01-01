# Agent staging bootstrap

The runnable Agent command is `go run ./cmd/ci-scope-agent` from this directory.
It fails closed unless all required staging configuration is present, acquires
the local owner lock, optionally consumes a one-time enrollment token, opens a
fenced server session, runs the local gate worker (when `CI_SCOPE_GATES_ROOT`,
`CI_SCOPE_GATES_SHA` and `CI_SCOPE_GATE_WORKSPACE` are set), sends heartbeats,
and closes the session on SIGTERM/SIGINT. It never launches a GitHub runner.

Required environment:

```text
CI_SCOPE_CONTROL_PLANE_URL=https://<control-plane-host>
CI_SCOPE_CREDENTIAL_PROOF=<device-credential-secret>
CI_SCOPE_V2_SHADOW_TOKEN=<staging-shadow-token>
CI_SCOPE_MACHINE_ID=<stable-machine-id>
CI_SCOPE_BOOT_ID=<current-boot-id>
CI_SCOPE_AGENT_INSTANCE_ID=<unique-agent-instance>
CI_SCOPE_CREDENTIAL_ID=<enrolled-credential-id>
CI_SCOPE_SESSION_REQUEST_ID=<unique-open-request-id>
CI_SCOPE_STATE_ROOT=/var/lib/ci-scope
```

`CI_SCOPE_CONTROL_PLANE_URL` is transport-neutral. For the VPS migration it
must point to the VPS HTTPS hostname; no Worker-specific URL or header is
required.

For production launchd, `CI_SCOPE_CREDENTIAL_PROOF` and
`CI_SCOPE_V2_SHADOW_TOKEN` may be omitted. The Agent then reads the device
credential from the macOS Keychain account named by `CI_SCOPE_CREDENTIAL_ID`
and the shadow token from account `shadow-token`, using service
`com.forkhorizon.ci-scope.agent`. Override the service or shadow-token account
with `CI_SCOPE_KEYCHAIN_SERVICE` or
`CI_SCOPE_V2_SHADOW_TOKEN_KEYCHAIN_ACCOUNT`. Do not put either secret in a
launchd plist, environment file, argument list, or Agent state directory.

Optional one-time enrollment configuration must be supplied as a complete set:

```text
CI_SCOPE_ENROLLMENT_TOKEN=<issuer-created-token>
CI_SCOPE_DEVICE_SECRET=<new-device-secret>
CI_SCOPE_ENROLLMENT_ISSUER=<server-enrollment-issuer-secret>
CI_SCOPE_POOL_IDENTITY=<configured-pool-identity>
```

`CI_SCOPE_DEVICE_SECRET`, enrollment tokens, and issuer secrets are accepted
only for the staging bootstrap seam. Production should source the credential
from Keychain/OS secret storage and must not persist these values in process
arguments, logs, or the Agent state directory.

The checks of a pull request run in the gates program of the pinned commit:
`bin/<CI_SCOPE_GATES_SHA>/ci-scope` in the folder that holds `CI_SCOPE_GATES_ROOT`, so
`~/.ci-scope/bin/<sha>/ci-scope` beside `~/.ci-scope/gates`. The agent never builds it:
`ci-scope upgrade` does, run in `~/.ci-scope/gates` at that commit, before the pin moves. When
it is missing or not executable, the job ends as an environment error, `gates binary for
<short sha> is missing: run ci-scope upgrade in ~/.ci-scope/gates`, and nothing is started;
there is no fallback. The program starts before the checkout is made and asks the server
meanwhile; it touches the checkout only after the line `go` on its input, which it gets
once the checkout is ready and the ci-gates copy is verified.

Optional timing controls are `CI_SCOPE_HEARTBEAT_INTERVAL_MS` (1 second to 24
hours) and `CI_SCOPE_HTTP_TIMEOUT_MS` (100 milliseconds to 5 minutes).

The agent takes jobs only while the Mac may work: lid open (or closed on AC power
with an external display), enough battery, not too hot. The battery setting is
`CI_SCOPE_BATTERY_MIN_PERCENT` (5 to 95, default 30). The current state is in
`$CI_SCOPE_STATE_ROOT/machine-state.json`; `go run ./cmd/ci-scope-signals` prints
the signals as they change. The signals need a macOS build with cgo; any other
build never takes a job.

Every 2 s the agent also reads the chip temperature: the hottest `PMU tdie*` sensor,
smoothed over 10 s (`smoothedC` in the state file; `rawHottestC` is the sensor itself). This
one value decides, is shown by the app and gives the maximum of a job. After its start it takes no job before the first read has
answered or failed, at most 4 s. From `CI_SCOPE_HEAT_HOLD_C` (default 95) it takes no
new job; what runs finishes all its checks. From `CI_SCOPE_HEAT_STOP_C` (default 105) it
also moves every process of its jobs into the background band of macOS (efficiency cores
only, slow disk access; much slower, so a test with a tight time limit can fail). A
check that fails after it was throttled is given back once and runs again; it is
reported as failed when heat was the last reason a Mac gave it back. A release build
that fails is always reported. If the chip stays at that limit for another 60 s, the
jobs are stopped and given back.

One smoothed value at the stop limit is enough for the throttle, which stays until the end of
the heat: 60 s in a row below the hold limit. Stops for heat have no limit: on a Mac
that is always too hot a job is given back each time and never reported. `job ... was
throttled for N s` in the agent's log names the jobs. A child inherits the band, so at
the end the agent takes out the whole tree of the job, also processes whose parents have
ended when it knows their group or session. Two kinds stay slow until they end: those of
an agent that was killed (SIGKILL) while it throttled, and one whose parents ended
before the agent saw it (it looks every 250 ms), when its group and session are not
known from another process of the job. The two limits are whole numbers from 40 to 110,
hold below stop; anything else stops the agent at its start, and no value turns the
limits off. macOS does not document these sensors: when they cannot be read (`sensors`
is `unavailable`), the limits do not count and the system thermal level alone protects
(`serious`: no new job, `critical`: stop). Each finished check reports its maximum as
`thermal`.

When the Mac may not work any more, the agent stops its running jobs within 2 s and
gives them back to the server; a release build ends as failed. Known limit: a
process whose parents have all ended, in a group and session with no leader left, is
not found and runs on. A sync of the shared ci-gates checkout is let finish (at most
5 s); one that is cut short all the same is repaired by the next job, which is why
`.git/ci-scope-sync` may exist in that checkout.

While a job runs with the lid open, the agent keeps the Mac from idle sleep with
one power assertion, listed by `pmset -g assertions` as `CI Scope agent: running
a check` (`keepAwake` in the state file). It stays after the last job until the
next claim finds nothing, at most 15 s when no claim is answered; a report of a
job that hangs keeps it up to the HTTP timeout. A pause, a sleep notice or a closed
lid ends it at once. The display still sleeps and locks, a closed lid still sleeps,
and macOS drops the assertion when the agent ends.
`go run ./cmd/ci-scope-signals -hold-for 30s` takes the same assertion by hand.

Before any sleep the agent stops its jobs and gives them back, for at most 5 s; it
takes no job again until the Mac is fully awake, also not in a background wake. An
announced sleep that never happens stops work for about a minute. If macOS does not
tell how awake the Mac is (`System Capabilities` of `IOPMrootDomain`) and the wake
notice is lost as well, the agent stays paused until the next wake notice.

The macOS launchd template and renderer are in
`watchdog/launchd/com.forkhorizon.ci-scope.agent.plist.tmpl` and
`watchdog/launchd/render-agent-plist.sh`. The renderer writes only non-secret
configuration into the plist; the Agent reads both production secrets from
Keychain at runtime. It does not install or start the service automatically.

The watchdog package currently has no executable or plist renderer. Do not
load `com.forkhorizon.ci-scope.watchdog.plist.tmpl` as a production service.
Once a signed watchdog binary and renderer exist, validate the rendered plist
with `watchdog/launchd/validate-watchdog-plist.sh <watchdog-path> <plist>`
before loading it; the guard rejects missing binaries and unresolved template
placeholders.

# Installed-parent supervision

`openabstractions serve runtime --supervised` uses an inherited stdin pipe for
its lifetime and stdout for one readiness acknowledgment: `READY 1\n`.
The executable checks that stdin is a pipe before creating files or listeners.
The parent supplies a private pipe and owns its sole write end. It closes that
end for shutdown. Parent death also closes that end; the child must not inherit
a copy of the writer. The Windows process tests exercise this ownership.

EOF requests cooperative context cancellation. Unexpected control bytes and
read errors fail the child. The [service resolver](https://openabstractions.github.io/reference.html#concept-facade.resolver-service) must initialize before the
acknowledgment is written. Independent provider failures remain observable
through resolution while healthy capabilities stay available. A failed or short readiness write
closes initialized listeners and fails startup. The marker reports local listener
initialization; capability-specific readiness remains available through the
resolver. Diagnostics use stderr. The parent must consume stdout and observe
both readiness and process exit.

A supervised runtime compares its image with the path it was started from
every 15 s, by the rule clients apply to it (`identity.SameSubjectProgram`).
When an installer has moved its image aside and another file holds the path,
every client refuses it ("server program mismatch"), so it exits with an error
and the host starts the installed file. The host's restart limit bounds a
mismatch that persists.

Foreground invocation keeps its existing signal handling. Supervised invocation
also responds to signals and does not join a blocked stdin reader during shutdown.
There is no global shutdown endpoint.

The Windows parent is `openabstractions serve supervisor`, with its launcher in
`internal/runtimehost`. The launcher supplies bounded startup, EOF shutdown and
forced process-tree termination. It attaches a kill-on-close Job Object during
process creation. Completion checks observe job accounting and captured process
handles within the shutdown budget; process churn that prevents complete
observation is reported as an error.

The host restarts a failed child after 2 s, 10 s and 30 s, and exits with
failure on the fourth consecutive failure; a child that ran five minutes resets
the count. Before its first launch it takes the account's supervisor claim
(`supervisor.lock` beside `host.log`) and exits cleanly when another
supervisor holds it, so concurrent starts from `start`, Restart Manager and
client activation run one runtime. The runtime takes its own state
directory's instance claim before it opens its log or binds a listener. Before
each launch the host refuses during an installer upgrade (exit status 1) and
exits cleanly when another runtime already answers the user's endpoint. Per-user, it holds a hidden session window for Restart Manager and
sign-out shutdown and calls `RegisterApplicationRestart("serve supervisor")` with
`RESTART_NO_CRASH|RESTART_NO_HANG|RESTART_NO_REBOOT` before the child is ready.
A supervisor started without a console window, by the windowless stub
`openabstractionsw.exe`, leaves that registration to the stub: the stub
registers the same command for itself and holds its own hidden session window,
so a restart opens no console.
Machine scope registers `openabstractions.exe serve supervisor --service` as the
per-user service template with `openabstractions host register`; the SCM
recovery policy restarts a host that fails. Startup diagnostics, including the
token's `TokenElevation` and `TokenElevationType`, go to
`%LOCALAPPDATA%\openabstractions\host\host.log`.

The runtime defaults to logging, configuration and managed durable jobs.
`openabstractions status --json` queries the generated baseline contract roster
through the resolver under the invoking account. It separately reports read-only
installation/supervision evidence. Running supervision does not establish
capability readiness; interrupted queries preserve unanswered results.

A runtime built before commit `51b4343b7`, 0.3.0 included, does not read
`asks/application.json` in the runtime's state directory once a later
runtime has written it: question records now carry the requester's
publisher, and the earlier reader refuses unknown fields (asks `ASK-P1`,
`ASK-A6`). To downgrade, stop the runtime and delete that file. Pending
questions and the answered question history are lost; the rights rules that
answers wrote stay in the rights policy and are unaffected.

Disposable installed recovery/removal checks, same-account multi-session
ownership and accepted-work recovery after forced termination remain pending.
The parent containment package currently supports Windows 10/Server 2016 and
later.

# Private smoke tests and process cleanup

An item's `scripts/install-local` builds `wi-smoke` beside its private `wi`.
Use it instead of starting the private binary directly:

```sh
/path/to/wi/builds/ITEM/bin/wi-smoke sh -c 'wi version; wi daemon start'
```

The command gets a fresh HOME, XDG roots, Pi directory, tmux directory, and
installation destinations. Wi credentials, sockets, item context, Git overrides,
and agent configuration from the calling environment are removed. `wi` on PATH
is a copy in this invocation's temporary directory, not the installed binary.
Optional bundled plugin executables are copied too. Operator configuration is
not copied. Configure a fake driver explicitly when a smoke test needs agents.

When the command exits or the wrapper receives HUP, INT, or TERM, `wi-smoke`
asks its daemon to stop, then reaps remaining private daemons, hosts, and their
observed children. A nonzero command exit code is preserved. Failed cleanup
returns nonzero and preserves the directory for inspection. Two invocations of
the same build use different executable paths and cannot clean up each other's
processes. Do not invoke the original build by an absolute path from inside the
command, or launch background work intended to outlive the wrapper.

`testutil.RunIsolatedTests` supervises a private copy of the test executable and
uses the same cleanup after fixture cleanup. The supervisor still runs when a
test panics, times out, or calls `os.Exit`. It also reaps descendants of the test
process, including helpers that re-execute an executable outside the private
directory. A surviving or unverifiable process fails the test run and preserves
its root. Successful fallback cleanup reports
the number of processes it found, so fixture leaks are visible in test output.

A run whose supervisor is itself killed (SIGKILL, a closed terminal) cannot
clean up. Each root records its supervisor's pid and start time in
`supervisor`, and every isolated run first sweeps the `/tmp/wi-tests-*` roots of
this user whose supervisor is gone: it stops the tmux servers on the root's
sockets, then the processes running the root's executables and their
descendants, and removes the root. A root without that file is left alone,
since a run may be starting in it. Real-binary fixtures live inside the run's
root, so the sweep covers their daemons too.

Cleanup selects kernel executable paths, not process names or argv text. It
checks each process's recorded start identity and executable again before each
signal. Each sweep gives TERM three seconds, then KILL three seconds. Cleanup
rechecks the process table and allows up to three sweeps for late-starting hosts.
It does not send signals to whole process groups. macOS uses `kern.procargs2`
for executable paths; Linux uses `/proc/PID/exe`.

No item-close hook scans shared build directories. A build may still be in use,
and its path alone is not evidence that it is safe to stop. The wrapper instead
owns one disposable namespace for the lifetime of one smoke command. Like any
process supervisor, it cannot run if the supervisor itself receives SIGKILL or
the machine crashes. Keep external command timeouts longer than the tests' own
timeout and cleanup allowance.

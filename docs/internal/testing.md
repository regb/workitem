# Testing notes

The normal suite (`go test ./...`) needs no live tmux server, coding agent or operator daemon. This note covers what goes beyond it.

## Isolation and cleanup

`testutil.RunIsolatedTests` runs a private copy of the test executable under a supervisor, with its own HOME, XDG roots and tmux directory. After fixture cleanup, and also when a test panics, times out or calls `os.Exit`, the supervisor reaps what is left: daemons, runtime hosts and their descendants. A surviving or unverifiable process fails the run and keeps its root; a successful fallback cleanup reports how many processes it found, so fixture leaks show in test output.

- Cleanup selects processes by kernel executable path (`kern.procargs2` on macOS, `/proc/PID/exe` on Linux), never by name or argv, and rechecks each process's start identity before each signal. It gives TERM three seconds, then KILL three seconds, for up to three sweeps, and never signals whole process groups.
- A supervisor that is itself killed cannot clean up. Each root records its supervisor's pid and start time, and every isolated run first sweeps this user's `/tmp/wi-tests-*` roots whose supervisor is gone. A root without that record is left alone.
- Keep external command timeouts longer than the tests' own timeout plus cleanup.
- `internal/daemonapi` runs at most four tests in parallel by default: each fixture is a daemon with background observation, Git commands and runtime hosts, and oversubscription shows up as missed deadlines. Do not raise deadlines to hide it; an explicit `-parallel` overrides the default.

## Smoke-testing a private build

An item's `scripts/install-local` builds `wi-smoke` beside its private `wi`. Use it instead of starting the private binary directly:

```sh
/path/to/wi/builds/ITEM/bin/wi-smoke sh -c 'wi version; wi daemon start'
```

The command gets fresh HOME, XDG roots, Pi and tmux directories; credentials, sockets, item context, Git overrides and agent configuration of the calling environment are removed, and `wi` on PATH is a copy private to this invocation. Operator configuration is not copied: configure a fake driver when a smoke test needs agents. When the command exits or the wrapper gets HUP, INT or TERM, `wi-smoke` stops its daemon and reaps what remains, as above, preserving the command's exit code. Do not call the original build by absolute path inside the command, or start background work meant to outlive the wrapper.

## Opt-in tests

**Claude native.** `scripts/test_claude_native.py` runs real items against the installed Claude CLI. It makes model requests on your account, so its native cases skip unless asked:

```sh
WI_TEST_CLAUDE_NATIVE=1 python3 scripts/test_claude_native.py -v
WI_TEST_CLAUDE_NATIVE=1 python3 scripts/test_claude_native.py ClaudeNativeTests.test_mode_switching -v
```

It skips when Claude (2.1.299 or later), Git or a supported login is missing; only the mode-switching case needs tmux. Settings: `WI_TEST_CLAUDE_EXECUTABLE` (default `claude`), `WI_TEST_WI_BINARY` (else it builds the source), `WI_TEST_CLAUDE_CONFIG_DIR` (default `CLAUDE_CONFIG_DIR`, then `~/.claude`), `WI_TEST_CLAUDE_MODEL` (default `haiku`), and `ANTHROPIC_API_KEY` as an alternative login, billed separately.

- The headless case covers successive turns, context recall, restart on the same conversation, image input, delta snapshots before settlement, a tool call, interrupt receipts, cancelling queued input, and a turn after abort, without a tmux server.
- The mode-switching case goes TUI, headless, TUI on one conversation and checks recall across each change.
- Each test uses a synthetic repository in private roots under `/tmp/wcn-*`, with onboarding and trust preconfigured; it never answers a live dialog. For a subscription login it copies only the credential file, mode 0600, and removes it afterwards. Transcripts and logs stay in the printed evidence directory: do not publish them.

**Slot drivers.** Tests of the drivers that need an engine run only when `SLOTDRIVER_LIVE` names them, comma-separated (`docker`, `apple`, `ssh`, `kubernetes`), and skip without Docker:

```sh
SLOTDRIVER_LIVE=ssh go test ./internal/slotdrivers/ssh/... -count=1
SLOTDRIVER_LIVE=docker SLOTDRIVER_LIVE_IMAGE=wi-slot go test ./internal/slotdrivers/container -count=1
SLOTDRIVER_LIVE=ssh,docker go test ./cmd/wi -run 'TestCLISSH|TestCLIDocker' -count=1 -v
SLOTDRIVER_LIVE=kubernetes go test ./internal/slotdrivers/kubernetes -run Live -count=1 -v
SLOTDRIVER_LIVE=kubernetes go test ./cmd/wi -run TestCLIKubernetes -count=1 -parallel 4 -v
```

`internal/slotdrivers/ssh/sshtest` stands in for a remote machine: a container running `sshd`, named `wi-sshtest-*` and removed when its test ends, behind a TCP bridge the test can cut (`Kill`), silence (`Outage`) and restore. The end-to-end tests of `cmd/wi/e2e_ssh_test.go` do so during an agent's turn and check that it arrives whole, once. The default suite covers the same losses without Docker, over the `directory` driver: `internal/daemonapi/api_relayed_link_test.go`.

`internal/slotdrivers/kubernetes/kubetest` is a cluster of the tests' own: k3s in a privileged container named `wi-kubetest-*`, one for each test process, removed when its tests end or by itself after an hour. Each test gets a namespace, a bridge to cut and a kubeconfig of its own; the caller's kubeconfig is never read. The slots' image is loaded into the node, so there is no registry. The tests need `kubectl` and Docker, and skip without them. The default suite tests the driver without a cluster, against a fake `kubectl` (`fake_test.go`), and the loss of a slot over the `directory` driver (`internal/daemonapi/api_lost_slot_test.go`).

`cmd/wi/e2e_restart_test.go` stops the daemon during a remote turn and starts it again, of the same build and of another, with the network up or down. `TestCLISSHLargeRepository` generates a large repository and logs what seeding, export and reuse take; it runs only when `SLOTDRIVER_LIVE` also names `large`.

To try things by hand, a machine that stays until told otherwise:

```sh
go run ./internal/slotdrivers/ssh/sshtest/cmd/remote up       # prints its address, key and placement profile
go run ./internal/slotdrivers/ssh/sshtest/cmd/remote kill     # or outage, restore, status
go run ./internal/slotdrivers/ssh/sshtest/cmd/remote down
```

`TestCLISSHClaudeStarts` starts Claude's own program on the machine without a login, and needs the image below. `TestCLISSHRealClaude` runs a real Claude agent there, and spends tokens. It needs an image with Claude, made from `scripts/slot-image` by `Dockerfile.agents` in `sshtest`, and a token:

```sh
SLOTDRIVER_LIVE=ssh SLOTDRIVER_LIVE_SSH_IMAGE=wi-sshtest-agents CLAUDE_CODE_OAUTH_TOKEN=... \
  go test ./cmd/wi -run TestCLISSHRealClaude -count=1 -v
```

**List latency.** Measurement tests sample `ListItems` with 780 records under sustained writes; they are skipped without their flag:

```sh
go test ./internal/coordinator -run '^TestListProjectionLoad$' -count=1 -v -args -list-load
go test ./internal/daemonapi -run '^TestListItemsLoad$' -count=1 -v -args -list-load
go test ./internal/daemonapi -run '^TestListCLIUnderLoad$' -count=1 -v -args -list-cli-load -list-pressure
```

The socket and CLI test enforces a one-second sample budget, an empirical regression threshold rather than a guarantee. What keeps lists fast: attention-ranked `ListItems` reads the actionability projection without reconciling observations or opening a write transaction (`wi list --inspect` asks for a fresh inspection), and job lists read published values without taking the persistence locks.

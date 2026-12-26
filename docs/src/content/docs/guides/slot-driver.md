---
title: Write a slot driver
description: Let Wi place items with a provider it does not know, such as a hosted sandbox.
---

A slot driver is an executable that makes places for items to run in, runs commands there, and destroys them. Wi has drivers for this machine, containers, VMs, SSH and Kubernetes. Write one to use anything else, such as the sandboxes of a hosting provider.

## What the provider must offer

- A Linux or macOS machine per slot, on amd64 or arm64, with a POSIX shell, Git, tmux for agents in a terminal, and the agents you want to run.
- A way to run a command in it with standard input and output as streams, and to learn its exit status. An agent keeps one such command open for its whole session. A provider that offers only "run this and return the output" does not do.
- A way to list the machines you made, with a label or a name of yours on each.

The slot needs no network for Wi: everything Wi sends crosses that command, its own build included. Agents need the network for their provider's API.

If the connection breaks, the agent works on in the slot and Wi connects again. So the provider must keep the machine, and what runs in it, while no command is open.

## Start from the example

[`slotdriver/example`](https://github.com/regb/workitem/blob/main/slotdriver/example/main.go) is a complete driver in one file of Go. Its slots are directories of your machine. Copy it, and replace the methods of `machines` with calls to your provider. The `ssh` and `kubernetes` drivers use the same public packages, and show what a careful driver adds:

| Package | Holds |
| --- | --- |
| `slotdriver/protocol` | The contract, and `Main`, which serves it for a type with a method per operation |
| `slotdriver/posixslot` | An exec over a command-line client: variables that never show on a command line, cancellation, terminals, exit statuses |
| `slotdriver/slotdrivertest` | The kit that checks a driver |

A driver may be written in any language. It reads one JSON request on standard input and writes one JSON response. See the [protocol](https://github.com/regb/workitem/blob/main/docs/slot-drivers.md#protocol).

## Get these right

- **Create is repeated.** Wi may crash after your provider made the machine and before it recorded it. It then creates again with the same slot ID, and must get the same slot. Name the machine after the slot ID, or look for its label.
- **List finds what Wi lost.** Label each machine with the owner and slot ID, and list by owner. `wi placement collect` destroys the slots it finds there that no item uses. A machine you do not list costs money until you notice.
- **"Missing" is an answer, not a guess.** Report a slot as missing only when the provider says so. If it cannot be reached, return an error: Wi waits for a slot it cannot reach, and replaces one that is missing.
- **A cancelled exec stops its process.** On SIGTERM, stop the process in the slot, then exit. Killing the client often leaves it running. `posixslot.Exec` does this.
- **Exit with 255 only for the driver's own failures.**
- **Declare only what is true.** Wi trusts what your driver says of its isolation, and shows that it is the driver that says so. Declare `persistent` and `stop` only if stopping a slot ends every process in it and keeps its files; without them each item gets a new slot. Declare `sockets` only if the slot shares this machine's Unix sockets, which no remote one does.

## Settings and secrets

List your settings in the description, and people see them in `wi placement drivers DRIVER` and in the web app. Mark an API key as `Secret`. A profile then names a secret Wi stores, and your driver reads the value with `slotprotocol.SecretValue`. Do not pass it on to the slot.

## Check it

Run the kit from a Go test, as [the example's test](https://github.com/regb/workitem/blob/main/slotdriver/example/main_test.go) does. It creates a slot, checks every operation, and destroys it. With a provider, this costs a few minutes of a machine.

Then register the driver in Wi's [configuration](../../reference/configuration/) and restart the daemon:

```toml
[slot_drivers.boxes]
command = ["/usr/local/bin/wi-boxes"]
```

Make a profile, and check it in a throwaway slot:

```sh
wi secret set boxes-key
wi placement profile add far --driver boxes --checkout-mode clone --isolation vm --set-secret api_key=boxes-key
wi placement doctor far --command claude
```

A driver runs as you, holds the provider's key, and sees everything Wi sends to a slot, the agents' logins included. Install only one you trust. Wi never takes one from a repository.

Items keep the driver command they started with. Leave the executable where it is until their slots are released, even after you remove it from the configuration.

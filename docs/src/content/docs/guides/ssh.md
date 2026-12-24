---
title: Run agents on a remote machine
description: Set up a placement profile that runs agents on a machine reached over SSH.
---

A placement profile over the `ssh` driver keeps an item's checkout and agent on another machine. The item, its conversation and its branch stay in your Wi: commits and messages come back as the agent works. The agent works on when your connection drops, and Wi reconnects by itself.

## Prepare the machine

The machine needs Linux, or macOS on Apple silicon, with Git, tmux for agents in a terminal, and the agents you want to run, such as Claude Code. It does not need Wi, which uploads its own build. For a Mac, read [Use a Mac](#use-a-mac) too.

1. Make an account for Wi alone. The driver isolates nothing: an agent can read everything its account can. That includes the checkouts, logins and secrets of the other work placed there, also by another placement profile that uses the same account. Make one account for each level of trust.
2. Make a key for it, without a passphrase, and authorize it:

   ```sh
   ssh-keygen -t ed25519 -N '' -f ~/.ssh/wi_box
   ssh-copy-id -i ~/.ssh/wi_box.pub wi@build.example.com
   ```

3. Connect once, to check and record the machine's host key:

   ```sh
   ssh -i ~/.ssh/wi_box wi@build.example.com 'git --version'
   ```

   It must print Git's version and nothing else: Wi refuses a login shell that prints for non-interactive sessions.
4. Where systemd ends a user's processes at logout (`KillUserProcesses=yes`), let them stay: `sudo loginctl enable-linger wi`.

Wi uploads the build for the machine's platform from the directory it is installed in. `scripts/install-local`, `scripts/release-local` and the Nix package put all of them there.

### Use a Mac

- Turn on **Remote Login** for Wi's account, in System Settings under General, Sharing. It needs no other right.
- Install the command line tools (`xcode-select --install`), which bring Git. Install tmux and the agents, for instance with Homebrew.
- Commands over SSH do not get the PATH of your terminal. Once you [added the profile](#add-the-profile), give it one that has Homebrew's programs:

  ```sh
  wi env set --place macbook PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
  ```

- Give the agent its login with a token, as [below](#give-the-agent-a-login). Claude Code keeps a login of its own in the keychain, which is locked for connections over SSH.
- Keep the Mac awake: agents stop while it sleeps, and go on when it wakes. A MacBook sleeps when its lid closes. On power, `sudo pmset -c sleep 0` keeps it from sleeping by itself.
- macOS keeps programs run over SSH out of Documents, Desktop and Downloads. Wi's directory, `~/.wi-slots`, is not in them; if you set `root`, keep it so.

## Add the profile

```sh
wi placement profile add build-box --driver ssh --checkout-mode clone \
  --set host=build.example.com user=wi identity_file=$HOME/.ssh/wi_box
wi placement doctor build-box --command claude
```

`host` may be an alias of your `~/.ssh/config`, whose settings apply. The [slot driver reference](https://github.com/regb/workitem/blob/main/docs/slot-drivers.md#remote-machines) lists every setting.

If the doctor does not find an agent that your own login does, give the profile its PATH:

```sh
wi env set --place build-box PATH=/home/wi/.local/bin:/usr/local/bin:/usr/bin:/bin
```

## Give the agent a login

An agent needs a login on the machine; your own computer's does not reach it. For Claude Code, give your provider account a token for this placement:

```sh
claude setup-token                              # prints a token
wi account login claude/NAME --place build-box  # asks for it, without showing it
```

If a secret of Wi already holds the token, name it instead. `wi account list` shows which secret each placement uses, by name only:

```sh
wi account login claude/NAME --place build-box --secret SECRET
```

You can also log in on the machine itself, as Wi's account there, and tell Wi so with `wi account login claude/NAME --place build-box --native`.

Claude Code needs no first run on the machine. When an agent starts, Wi marks its onboarding done, its checkout trusted and its permission warning accepted, in the configuration of that account (`~/.claude.json` and `~/.claude/settings.json`). This is one more reason to give Wi an account of its own.

## Start work there

```sh
wi new --place build-box --title 'Speed up the build' --start --prompt 'Find what is slow.'
```

In `wi web`, pick the machine from the machine chip of the New box. To send all new items of a repository there, make it the default with `wi placement default build-box --repo NAME`.

## What stopping ends

Stopping or releasing a checkout ends the processes started in it, those left in the background too. A process can still get away:

- on Linux, one that dropped its environment (`env -i`, or a service that starts with a clean one), since Wi knows its processes by a variable;
- on macOS, a program Apple ships, such as `sh` or `sleep`, that outlived what started it, left its process group and works outside of the checkout. macOS does not tell the environment of these.

Neither happens in ordinary work. After an agent that starts services, look with `ps` as Wi's account.

## What it costs

Everything crosses the connection as Git bundles, so only what changed is sent. Over a connection without delay, a repository of 40,000 files and 170 MB of history took:

| Step | Time |
| --- | --- |
| First checkout in a new slot | 6.5 s |
| Start in a slot kept from earlier work | 2.6 s |
| Bringing a commit or changed files back | 0.6 s |
| Releasing the checkout | 1.1 s |

The first checkout sends the whole history, so on a real network its size over your bandwidth comes on top. Later work in a kept slot sends only what is new.

## When the connection drops

The agent goes on with its turn. Meanwhile `wi agent status` says `reconnecting`, then `unreachable` after 30 seconds, with the time the connection was lost; messages to the agent are refused. When the machine is reached again, everything the agent did arrives, once and in order, and its status returns.

## When Wi restarts

Stopping Wi's daemon, or installing a new version of Wi, does not stop agents on the machine either. They go on with their turn, and the new daemon takes them up again with their conversation and changes, once. If an agent runs a `wi` command meanwhile, the command waits up to 30 seconds for the daemon.

An agent keeps the version of Wi that started it. After an update, restart idle agents to give them the new one.

## When the machine stays out of reach

A machine that never comes back in reach should not run an agent forever. After the profile's orphan timeout, 24 hours unless you set another, the machine stops the agent by itself:

```sh
wi placement profile put build-box --orphan-timeout 4h --driver ssh --checkout-mode clone \
  --set host=build.example.com user=wi identity_file=$HOME/.ssh/wi_box
```

`put` replaces the whole profile, so repeat its other options. The timeout applies to checkouts claimed afterwards. Wi reports an agent stopped this way as stopped, with the reason; send it a message to go on with the same conversation.

To give up on an agent out of reach, stop it with `wi agent runtime stop --item ITEM --force`. This does not wait for the machine: what runs there ends at the orphan timeout, or when the item's agent is started again.

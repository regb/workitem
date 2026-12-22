---
title: Run agents on a remote machine
description: Set up a placement profile that runs agents on a machine reached over SSH.
---

A placement profile over the `ssh` driver keeps an item's checkout and agent on another machine. The item, its conversation and its branch stay in your Wi: commits and messages come back as the agent works. The agent works on when your connection drops, and Wi reconnects by itself.

## Prepare the machine

The machine needs Linux with a POSIX shell, Git, tmux for agents in a terminal, and the agents you want to run, such as Claude Code. It does not need Wi, which uploads its own build.

1. Make an account for Wi alone. The driver isolates nothing: an agent can read everything its account can.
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

`scripts/install-local` builds the Linux builds Wi uploads next to `wi`.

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

An agent also needs a login there. Log in on the machine as that account, or pass a token by name from the daemon's environment with `--pass-environment CLAUDE_CODE_OAUTH_TOKEN`. A profile whose agents get a token from Wi's secrets works as on any placement.

## Start work there

```sh
wi new --place build-box --title 'Speed up the build' --start --prompt 'Find what is slow.'
```

## When the connection drops

The agent goes on with its turn. Meanwhile `wi agent status` says `reconnecting`, then `unreachable` after 30 seconds, with the time the connection was lost; messages to the agent are refused. When the machine is reached again, everything the agent did arrives, once and in order, and its status returns.

A machine that never comes back in reach should not run an agent forever. After the profile's orphan timeout, 24 hours unless you set another, the machine stops the agent by itself:

```sh
wi placement profile put build-box --orphan-timeout 4h --driver ssh --checkout-mode clone \
  --set host=build.example.com user=wi identity_file=$HOME/.ssh/wi_box
```

`put` replaces the whole profile, so repeat its other options. The timeout applies to checkouts claimed afterwards. Wi reports an agent stopped this way as stopped, with the reason; send it a message to go on with the same conversation.

To give up on an agent out of reach, stop it with `wi agent runtime stop --item ITEM --force`. This does not wait for the machine: what runs there ends at the orphan timeout, or when the item's agent is started again.

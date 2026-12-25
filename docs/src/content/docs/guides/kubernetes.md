---
title: Run agents in Kubernetes
description: Set up a placement profile that runs each agent in a pod of a cluster.
---

A placement profile over the `kubernetes` driver runs each item's checkout and agent in a pod of its own. The pod is made when work starts and deleted when the item releases its checkout. The item, its conversation and its branch stay in your Wi.

## Prepare the cluster

1. Install `kubectl` where Wi's daemon runs, with a context for the cluster in your kubeconfig.
2. Make a namespace for the pods:

   ```sh
   kubectl --context work create namespace agents
   ```

3. Push an image the cluster can pull. It needs a shell, Git, tmux for agents in a terminal, and the agents you want to run. It does not need Wi, which uploads its own build. `scripts/build-slot-image` builds one to start from:

   ```sh
   scripts/build-slot-image --engine docker
   docker tag wi-slot registry.example.com/wi-slot:1
   docker push registry.example.com/wi-slot:1
   ```

   Build it for the architecture of the cluster's nodes.

Your context's account must be allowed to create, get, list and delete pods in the namespace, and to create and get `pods/exec`.

Wi uploads its Linux build from the directory it is installed in, where every way of installing it puts one.

## Add the profile

```sh
wi placement profile add cluster --driver kubernetes --checkout-mode clone \
  --isolation container \
  --set image=registry.example.com/wi-slot:1 context=work namespace=agents cpus=2 memory=4Gi storage=20Gi
wi placement doctor cluster --command claude
```

Always name the context and the namespace, so that a later `kubectl config use-context` does not move where Wi looks. The [slot driver reference](https://github.com/regb/workitem/blob/main/docs/slot-drivers.md#kubernetes) lists every setting, such as pull secrets, node selectors and limits.

## Give the agent a login

Your own computer's login does not reach the pod. For Claude Code, give your provider account a token for this placement:

```sh
claude setup-token                            # prints a token
wi account login claude/NAME --place cluster  # asks for it, without showing it
```

Wi sends the token to the pod only when the agent starts. It is not in the pod's description, where others of the cluster could read it.

## Start work there

```sh
wi new --place cluster --title 'Speed up the build' --start --prompt 'Find what is slow.'
```

If the pod cannot start, Wi says why in Kubernetes' words, such as an image it cannot pull or a node with too little memory, and leaves no pod behind.

## When the connection drops

The agent goes on with its turn, also while Wi restarts, and what it did arrives once Wi reaches the cluster again. This works as [on a remote machine](../ssh/#when-the-connection-drops).

## When the pod is evicted

A cluster may end a pod at any time, for example when a node is drained or runs out of memory. `wi agent status` then shows the agent as stopped, with the cluster's reason. Send it a message to go on:

```sh
wi send ITEM 'Go on where you stopped.'
```

It gets a new pod with the item's branch and its conversation, and is told that its checkout is new. **What had not reached Wi is lost.** Wi takes commits and changes at the end of each turn, so ask for commits during long work, and give the pods the `memory` and `storage` they need: a pod that uses more than it requests is among the first to be evicted.

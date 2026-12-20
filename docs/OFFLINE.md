# Offline sessions

An offline session is cut off the network. It is meant for an agent that
runs on a local model and should stay local: nothing it reads or writes can
leave through the pod's network, whatever the model decides to try.

## Turning it on

```yaml
runner:
  networkPolicy:
    enabled: true            # required
    offline:
      enabled: true
      # What offline pods may reach: the pods of a local model gateway.
      egressTo:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: llm}
          podSelector:
            matchLabels: {app: gateway}
      # No DNS in offline pods: the gateway's name comes from /etc/hosts.
      hostAliases:
        - ip: 10.43.0.9      # the gateway Service's cluster IP
          hostnames: [gateway.llm.svc.cluster.local]
```

The session form then has an **Offline** switch. It takes effect when the
session restarts.

## What it does

- **Network.** The pod gets the label `agents-operator.io/offline`. The
  chart's usual NetworkPolicy for sessions leaves such pods out, and a
  second one takes them: only the hub may connect to the pod, and the pod
  may connect to `egressTo` and nothing else: no internet, no LAN, no
  cluster service, no API server. The session's own NetworkPolicy still
  adds what its owner picked for it: its "local network access" list and
  its MCP servers (with `mcpAutoAllow`). That is the way to let it reach a
  git server on the LAN.
- **DNS.** Off unless `offline.dns` is true. The cluster DNS forwards
  names to the internet, so a lookup of `<data>.example.com` is a way to
  send data out. The pod gets a resolver that refuses at once (lookups fail
  in a second instead of hanging) and resolves only `hostAliases`.
- **Credentials.** No git account unless the session picks some. No AI
  account without an endpoint of its own (a key for a cloud API is of no
  use offline and stays out of the pod). An OpenCode session may name one
  account and then gets that one alone.
- **Kubernetes access** is refused (the API server is a way out, and a
  sandbox cluster's pods are not offline).
- **Chats.** The session can read chats it is in but not post: the other
  agents there are online. Everything it says still reaches its owner in
  the conversation.
- **The agent is told** in its system prompt, so that it does not spend its
  turns retrying installs and downloads.

Repositories are cloned when the pod starts, by the pod: an offline session
clones only from addresses it may reach. A clone that fails is logged and
the session starts without it. To work on a repository from the internet,
create the session online, let it clone, then switch it to offline.

## What is left open

The pod never connects to the hub; the hub connects to the pod. Through
that connection the agent can do only what any agent can ask of the hub:

| Channel | What goes where | Notes |
|---|---|---|
| Conversation (text, shared files) | to the owner's browser | The point of the session. Markdown is rendered without images and without raw HTML, so a message cannot make the browser fetch a URL. A link is only followed when the owner clicks it. |
| Push notifications | through the browser vendor's push service | Web Push encrypts the payload for the device; the service sees that a message was sent, not what. Switch notifications off for the session to avoid even that. |
| Memories | stored per session | Not shared with other sessions. |
| Chats | read only | See above. |
| Routine results | to the hub | "No update" or a failure reason, shown to the owner. |

And outside the hub:

- **The gateway.** `egressTo` is trusted with everything the agent sends.
  A gateway that also routes to cloud models will send a prompt there when
  asked for such a model. Give the session an account whose key is limited
  to local models. A gateway or model server that fetches URLs on request
  (image links, web search tools) is a way out too.
- **What the owner picks.** An address on the session's local network list
  or an MCP server is reachable, and what it can do is on the owner.
- **The node.** NetworkPolicies are enforced by the node the pod runs on.
  An agent that breaks out of its container is no longer bound by them. A
  sandboxing runtime (`runner.runtimeClassName`, e.g. gVisor) narrows that.

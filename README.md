# Periscope

**Find out why your Kubernetes workload is broken, and fix it, without leaving
the terminal.**

![Periscope finding out why a deployment keeps crashing](docs/demo.gif)

A pod is in `CrashLoopBackOff`. With kubectl you describe it, read the events,
fetch the previous logs, look for the config map it wants, and put the pieces
together yourself. In Periscope you press `enter` on it: one page tells you
what is wrong, what the container printed before dying, and what to open next.

Periscope (`kscope`) is a terminal UI for Kubernetes with the layout of a
desktop app: resources on the left, tabs on the right. It is as fast on the
keyboard as k9s and works fully with the mouse.

## Is it for you?

- **You develop on Kubernetes** and want to know why your deployment does not
  start, without learning ten kubectl commands first.
- **You run clusters** and need logs, shells, drains, rollbacks, Helm, Flux,
  Argo CD and certificates in one place, also over SSH.
- **You are on call** and want production protected from your own typos.

It is a single binary: nothing to install in the cluster, and it uses the
kubeconfig and the permissions you already have.

## What you get

- **A diagnosis, not a dump.** Crashes, OOM kills, failing probes, missing
  secrets and unschedulable pods, explained on one page with the last output.
- **Logs that follow the workload.** All the pods of a deployment together, any
  time range, and the logs of pods already gone if you have Loki.
- **Safe editing.** A YAML editor that knows your CRDs and shows the diff the
  server would apply. Secrets are edited as plain text.
- **Guard rails.** Make `*prod*` read-only, color it red, or ask for the
  object's name before deleting. See who can do what in RBAC.
- **Risks in plain sight.** Who holds dangerous permissions, which images are
  out of date, and what [trivy](https://trivy.dev) finds in them.
- **Your tools, built in.** Nearly twenty integrations, detected by themselves: Helm,
  Flux, Argo CD, cert-manager, Prometheus, Velero, databases and more.
- **Everything else at hand.** Shells, files in containers and volumes,
  port-forwards that reconnect, metrics, node drains, a kubeconfig manager.

[All the features](docs/features.md) ·
[Keys](docs/keys.md) ·
[Configuration](docs/configuration.md)

## Install

With Homebrew (macOS and Linux):

```bash
brew tap dedo1911/kube-periscope https://github.com/dedo1911/kube-periscope
brew install dedo1911/kube-periscope/kscope
```

With [Scoop](https://scoop.sh) (Windows):

```powershell
scoop bucket add kube-periscope https://github.com/dedo1911/kube-periscope
scoop install kube-periscope/kscope
```

With Go:

```bash
go install github.com/dedo1911/kube-periscope/cmd/kscope@latest
```

Or take a `.deb`, an `.rpm` or an archive for Linux, macOS or Windows (amd64
and arm64) from the
[latest release](https://github.com/dedo1911/kube-periscope/releases/latest):
[how to install and verify them](docs/install.md).

## Start

```bash
kscope                       # the current context
kscope --context staging -A  # another context, all namespaces
kscope --read-only           # look, don't touch
```

Then `enter` opens, `a` lists what you can do with an object, `:` jumps to any
resource and `?` shows every key.

## Contributing

Bug reports and pull requests are welcome. Periscope is written in Go:

```bash
go build -o kscope ./cmd/kscope
go test ./...
```

What is planned is in [TODO.md](TODO.md).

## License

Copyright (C) 2026 Dario Emerson and the Periscope contributors. Free software
under the [GNU AGPL v3](LICENSE), with the additional terms in
[NOTICE](NOTICE): use it, change it and redistribute it, also commercially,
keeping the attribution and sharing the source of what you distribute or offer
over a network. The license texts are what counts, not this summary.
Contributions are accepted under the same license; the licenses of the
libraries are in `THIRD_PARTY_NOTICES`, in every release archive.

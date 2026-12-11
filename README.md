# Periscope

A terminal UI for Kubernetes with a Lens-like layout: the resource tree on the
left, everything you open in tabs on the right. Fast and keyboard-driven like
k9s, and fully usable with the mouse. The binary is called `kscope`.

```
 ⎈ Periscope   context: prod ▾   namespace: default ▾                                  ? help
╭─ prod ──────────────────╮ 1 Pods ×   2 logs api-7d9f… ×   3 Certificates ×
│/ filter                 │╭─ Pods · default · 3 ─────────────────────────────────────────╮
│─────────────────────────││ / filter   wide   actions ▾   ● live                         │
│▾ Cluster                ││ NAME              READY  STATUS            RESTARTS  AGE  CPU  │
│  Nodes                  ││ api-7d9f8-x2k4p   1/1    Running           0         3d   12m  │
│  Namespaces             ││ worker-0          0/1    CrashLoopBackOff  12        5h   1m   │
│  Events                 ││ web-5c8b7-qq81z   1/1    Running           0         2m   3m   │
│▾ Workloads              ││                                                              │
│  Pods                   ││                                                              │
│  Deployments            ││                                                              │
│▸ Custom Resources       ││                                                              │
╰─────────────────────────╯╰──────────────────────────────────────────────────────────────╯
 LIST  ⏎ describe  a actions  y YAML  l Logs  s Shell  e Edit  ctrl+d Delete  / filter
```

## Features

- **Lens-like layout**: a sidebar with the resources grouped as in Lens
  (Cluster, Workloads, Config, Network, Storage, Access Control, Custom
  Resources, Other) and tabs for lists, YAML, describe, logs, shells and
  port-forwards. The context and namespace are switched from the top bar.
- **Live lists** of any resource, built-in or custom: the same columns as
  `kubectl get` (server-side tables, so CRDs show their own printer columns),
  updated through watches. Sort by any column, filter, wide mode, rows colored
  by status, CPU and memory from metrics-server for pods and nodes.
- **Custom resources**: every CRD is discovered and listed under its API
  group; `ctrl+r` picks up CRDs installed while Periscope is running.
- **Describe** (kubectl's own describers) and **YAML** views, with search,
  wrapping and syntax coloring.
- **Logs, stern-style**: the logs of a deployment, statefulset, daemonset,
  replicaset, job or service aggregate all its pods and containers in one tab,
  in time order, each line prefixed with its (colored) pod. Pick any subset of
  pods; while "all pods" is selected, new pods (a rollout, a scale-up) join
  automatically, and streams reconnect after container restarts. Follow,
  timestamps, previous containers, container filter and search.
- **Shell** into containers in a tab (a real terminal emulator: colors,
  full-screen programs, mouse, 10,000 lines of scrollback), without needing
  `kubectl`.
- **Edit** in your `$KUBE_EDITOR`/`$EDITOR`, **scale**, rollout **restart**,
  **delete**, **cordon/uncordon**, all behind a confirmation.
- **Metrics charts** for pods, workloads (deployment, statefulset,
  daemonset, replicaset, job) and nodes: CPU, memory, network in/out and disk
  read/write. With Prometheus (found automatically and queried through the
  API server, no port-forward) the charts show up to 7 days of history;
  without it, CPU, memory and network are sampled live from the kubelet.
- **Top Pods** (optionally on one node) and **Top Nodes**: usage against
  limits and allocatable, requests, pods per node, network and disk rates.
- **Overview** dashboard: capacity, nodes, pods with problems, workloads not
  available, recent warning events, firing alerts.
- **Extensions**, detected automatically:
  - **Helm**: releases with chart, app version and who manages them (Helm or
    Flux); values, manifest, history and notes; rollback and uninstall
    (through the `helm` CLI, with a warning for Flux-managed releases).
  - **Flux**: readiness of every Flux object, what is not ready or
    suspended; reconcile, suspend and resume on any Flux object.
  - **cert-manager**: certificates by expiry, issuer health.
  - **External Secrets**: what is not synced, store health, force sync.
  - **LINSTOR** (Piraeus): nodes, storage pool usage, DRBD replicas by
    claim with what is degraded, volume snapshots, Piraeus operator
    objects. Reads the LINSTOR controller API (port 3370) through the API
    server.
  - **Databases**: CloudNativePG, Percona (MongoDB, XtraDB, MySQL), MariaDB,
    Zalando Postgres, Oracle MySQL, MongoDB Community and Dragonfly in one
    list: state, ready members, version, latest backup and failures, operator
    objects (users, grants) that are not ready.
  - **Gateway API**: gateways and listeners, routes as hostname → backend,
    routes that are not accepted or have no backends, Envoy Gateway policies
    and what they target.
  - **Cilium**: agents per node, endpoints, LoadBalancer IP pool usage, the
    address and announcing node of every LoadBalancer service, network
    policies.
  - **Prometheus Operator**: targets up/down per ServiceMonitor, PodMonitor
    and ScrapeConfig, monitors without targets, rules failing to evaluate.
  - **Velero**: storage locations, schedules and whether one missed its
    run, recent backups with errors and expiry, restores, data movers,
    repositories; B on a schedule starts a backup now.
  - **external-dns**: the records requested through DNSEndpoints by zone,
    names requested twice, the external-dns controllers.
  - **KubeVirt**: the KubeVirt and CDI operators, virtual machines (node,
    IP, size, guest OS) and data volumes; start, stop and restart a VM.
  - **fail8ban**: ban targets (mode, prefixes, protection, last apply, where
    the bans come from), feeds, GeoIP rules and honeypots, jails and
    scenarios, log inputs, notifiers, and what needs attention.
  - **Actions runners** (Actions Runner Controller): scale sets with their
    limits, runners and the job each one is running, failed runners.
  - **KEDA**: ScaledObjects and ScaledJobs, active/paused, pause and resume.
  - **Prometheus alerts**: firing alerts from Alertmanager by severity.
  - **OpenCost**: cost by namespace, controller, pod or node over 1, 7 or
    30 days.
- **Port-forwards** to pods, services and workloads, listed in their own tab
  (open in the browser, stop).
- **Mouse support**: click in the sidebar to open, click/double click/right
  click rows (actions menu), click column headers to sort, click and middle
  click tabs, click the toolbar buttons and the context/namespace selectors,
  wheel everywhere. Mouse events are forwarded to programs in shells that ask
  for them.
- **Exec credential plugins** (`kubectl oidc-login`, `aws eks get-token`,
  ...): before connecting, Periscope hands the terminal to the plugin, so
  a browser login or a prompt works; then the TUI comes back.
- **Read-only mode** (`--read-only`) disables everything that changes the
  cluster: safe for production clusters.

## Install

Download the archive for your system from the
[latest release](https://github.com/dedo1911/kube-periscope/releases/latest)
(Linux, macOS and Windows, amd64 and arm64), extract it and put `kscope`
somewhere on your `$PATH`.

With Homebrew (macOS and Linux):

```bash
brew tap dedo1911/kube-periscope https://github.com/dedo1911/kube-periscope
brew install dedo1911/kube-periscope/kscope
```

Use the full name the first time: Homebrew does not load casks from
third-party taps by their short name until they are trusted, and installing by
full name trusts it. Afterwards `brew upgrade kscope` keeps it up to date.

With Go:

```bash
go install github.com/dedo1911/kube-periscope/cmd/kscope@latest
```

If you download the macOS binary by hand, clear its quarantine flag first:
`xattr -d com.apple.quarantine kscope` (Homebrew does this for you).

## Usage

```bash
kscope                       # current context, the context's namespace
kscope --context staging -A  # another context, all namespaces
kscope -n kube-system        # start in a namespace
kscope --read-only           # look, don't touch
```

| Flag | Meaning |
| --- | --- |
| `--context` | kubeconfig context (default: current context) |
| `-n`, `--namespace` | namespace to show (default: the context's namespace) |
| `-A`, `--all-namespaces` | start with all namespaces |
| `--kubeconfig` | kubeconfig file (default: `$KUBECONFIG` or `~/.kube/config`) |
| `--read-only` | disable edit, delete, scale, restart, shell and cordon |
| `--no-mouse` | keep the terminal's own text selection |
| `--version` | print the version |

Prometheus is looked up among the cluster's services (a `prometheus` service
on port 9090, VictoriaMetrics on 8428); set
`KSCOPE_PROMETHEUS=namespace/service:port` to choose one. Charts need
cAdvisor and node-exporter metrics (kube-prometheus-stack provides both); the
user needs `services/proxy` for Prometheus, Alertmanager, OpenCost and LINSTOR and
`nodes/proxy` for the kubelet fallback.

Authentication works as in `kubectl`: client certificates, tokens and exec
plugins (cloud providers, OIDC) from your kubeconfig.

### Keys

Press `?` inside Periscope for the full list.

| Where | Keys |
| --- | --- |
| Everywhere | `tab`/`esc` sidebar ⇄ tabs · `:` go to any resource · `c` context · `n` namespace · `A` all namespaces · `1`–`9` tabs · `[` `]` previous/next tab · `x` close tab · `P` port-forwards · `ctrl+b` hide sidebar · `q` quit |
| Sidebar | `↑↓` move · `←→` collapse/expand · `enter` open · `o` open in a new tab · `/` filter |
| Overview & extensions | sidebar *Cluster* → Overview, Top Nodes, Top Pods · sidebar *Extensions* · `:` lists them too |
| Metrics | `M` on a pod, workload or node · `-`/`+` time range · `T` on a node: its top pods |
| Lists | `enter` describe (on a namespace: use it; on a CRD: list it) · `a` or right click: actions · `d` describe · `y` YAML · `e` edit · `l` logs · `s` shell · `f` port-forward · `S` scale · `R` restart · `ctrl+d` delete · `C`/`U` cordon/uncordon · `/` filter · `w` wide · `←→` scroll sideways · `o`/`O` sort |
| Flux, ESO, KEDA objects | `R` reconcile / force sync · `S` suspend / pause · `U` resume |
| Helm releases | `enter` summary · `v` values · `y` manifest · `h` history · `R` rollback · `ctrl+d` uninstall |
| YAML, describe, logs | `/` search · `n`/`N` next/previous match · `w` wrap · `←→` scroll sideways |
| Logs | `p` pick pods (workloads) · `c` container · `f` follow · `t` timestamps · `v` previous containers · `r` restart streams |
| Shell | every key goes to the container; `ctrl+g` introduces a command: `ctrl+g s` sidebar, `ctrl+g x` close, `ctrl+g u` scroll history, `ctrl+g ?` help |

## Building

```bash
go build -o kscope ./cmd/kscope
go test ./...
```

Releases are built by GoReleaser when a `v*` tag is pushed; the Homebrew cask
in `Casks/` is updated by the release job.

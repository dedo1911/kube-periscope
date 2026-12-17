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
│  Nodes                  ││ api-7d9f8-x2k4p   ■ ■    Running           0         3d   12m  │
│  Namespaces             ││ worker-0          ■      CrashLoopBackOff  12        5h   1m   │
│  Events                 ││ web-5c8b7-qq81z   ■      Running           0         2m   3m   │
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
  updated row by row through watches, also in large clusters; lists you may
  not watch are read again every few seconds. Sort by any column, filter
  (words, `!word`, `~regex`, `l:app=web` for labels), wide mode, rows colored
  by status, CPU and memory from metrics-server for pods and nodes. In the
  pod list READY is a square per container: green running, red failed, gray
  terminated, yellow starting or not ready.
- **Several objects at once**: mark rows with `space` (`ctrl+a`: all the rows
  shown), then delete, restart, scale, cordon or uncordon them together. The
  confirmation lists them, and a tab shows how each one went.
- **Files** (`F` on a pod, a workload or a persistent volume claim): browse the
  files of a container, view them, edit them (`e` in the built-in editor, `E`
  in `$EDITOR`), download and upload files and directories, create
  directories and delete. An edited file keeps its owner, mode, tabs and line
  endings; the changes are shown before they are written, and a file changed
  in the container meanwhile is not overwritten without asking (`:w!`). Text
  files up to 1 MiB can be edited. A claim is read through a running container
  that mounts it, or through a helper pod (busybox) deleted when the tab, and
  the editors opened from it, are closed. It uses the tools of the image (`sh`, `find`, `stat`, `tar`), so a
  distroless container cannot be browsed.
- **Custom resources**: every CRD is discovered and listed under its API
  group; `ctrl+r` picks up CRDs installed while Periscope is running.
- **Describe** (kubectl's own describers) and **YAML** views, with search,
  wrapping and syntax coloring.
- **Logs, stern-style**: the logs of a deployment, statefulset, daemonset,
  replicaset, job or service aggregate all its pods and containers in one tab,
  in time order, each line prefixed with its (colored) pod. Pick any subset of
  pods; while "all pods" is selected, new pods (a rollout, a scale-up) join
  automatically, and streams reconnect after container restarts. Follow,
  timestamps, previous containers, container filter and search; `&` shows
  only the lines matching a filter and `J` makes JSON lines readable. Wrap,
  timestamps and JSON stay as you last set them.
- **Shell** into containers in a tab (a real terminal emulator: colors,
  full-screen programs, mouse, 10,000 lines of scrollback), without needing
  `kubectl`.
- **Database client** (`Q` on a pod, a workload or a database operator's
  object, also in the *Databases* dashboard): the engine's own client in a
  terminal tab, logged in as the administrator with the credentials the
  container already has (environment variables, `*_FILE` files, the
  operators' secrets and local sockets). Periscope never reads the
  passwords: a script in the container finds them by name. PostgreSQL
  (also TimescaleDB, PostGIS, Spilo), MySQL, MariaDB, Percona, Redis,
  Valkey, KeyDB, Dragonfly, MongoDB, RabbitMQ (`rabbitmqctl` and
  `rabbitmq-diagnostics`), ClickHouse, Cassandra and ScyllaDB, SQL Server,
  CockroachDB, YugabyteDB and Neo4j. For an operator's cluster the client
  opens on the primary. When the container has no client (distroless
  images such as Dragonfly), Periscope offers a helper pod with the official
  client image and the environment of the database's container; the pod is
  deleted when the tab is closed.
- **Debug containers** (`b`): like `kubectl debug`, an ephemeral container
  (busybox by default) is added to the pod, sharing the processes of its
  main container, and a shell opens in it; useful for distroless images.
- **Shell on a node** (`s` on a node): a privileged pod with the host's PID,
  network and IPC namespaces is started on the node and `nsenter` gives a
  root shell; the pod is deleted when the tab is closed, and ends by itself
  after 8 hours if Periscope could not delete it.
- **Built-in YAML editor** with vim keys (normal, insert, visual and line
  visual modes, counts, operators and text objects, registers, undo/redo,
  `.`, search, auto-indent) for viewing (`y`), editing (`e`) and creating
  resources (`N` or *+ new* in a list, `Y` duplicates an object). It reads
  the API server's OpenAPI schema, CRDs included: syntax highlighting, the
  path and type of the field under the cursor, completion of the fields
  that are missing at that level and of enum and boolean values,
  `kubectl explain`-like documentation (`K`), unknown fields underlined in
  red. `:w` applies with strict server-side validation, `:check` is a dry
  run; errors show below the text. Before applying, `:w` shows the diff
  between the live object and what the server would store (a server-side
  dry run) and asks; `:diff` only shows it, `:w!` applies at once. Closing the
  tab, switching context or quitting with unsaved changes asks first.
  With `editorKeys: micro` the editor has no modes and takes the keys of
  [micro](https://micro-editor.github.io): typing inserts, shift with the
  arrows selects, `ctrl+s` applies (with the same diff), `ctrl+q` closes,
  `ctrl+c`/`ctrl+x`/`ctrl+v` copy, cut and paste through the system
  clipboard, `ctrl+z`/`ctrl+y` undo and redo, `ctrl+f` finds, `ctrl+e`
  runs a command (`check`, `diff`, `e!`...) and `f1` explains the field.
  `:set keys=micro` (or `set keys=vim`) switches for the session.
  `E` opens `$KUBE_EDITOR`/`$EDITOR` instead, with the same validation and
  diff before applying.
- **Scale**, rollout **restart**, **delete**, **cordon/uncordon**, all
  behind a confirmation.
- **Drain** a node (`D`): it is cordoned and its pods are evicted through the
  Eviction API, so PodDisruptionBudgets are respected (refused evictions are
  retried); DaemonSet and static pods stay. The confirmation lists what will
  be evicted and what blocks a normal drain (pods without a controller,
  emptyDir data); progress is shown live in a tab.
- **Rollout history and undo** (`h`) for deployments, statefulsets and
  daemonsets: revisions with their images and change cause; pick one to see
  what changes in the pod template, then roll back to it.
- **Change an image** (`i`) of a deployment, statefulset, daemonset or cron job
  without editing its YAML.
- **CronJobs**: run now (`t`, creates a job from the template), suspend and
  resume (`S`/`U`).
- **Secrets decoded** (`D` on a secret): the data decoded from base64,
  multi-line values as blocks, binary values flagged; values stay hidden
  until `s` reveals them.
- **Related objects** (`r`): owners up to the top, what the object owns down
  to its pods, the services selecting it or the pods it selects, the config
  maps, secrets, claims and service account it uses, who uses a config map
  or secret, ingresses routing to a service, the node a pod runs on, the PV
  of a claim, HPAs; every line can be opened or acted on.
- **Events of one object** (`v`): a live list of just its events.
- **Copy** (`ctrl+y`): the name of the selected object; in YAML, describe and
  logs, the text (or only the lines matching the search). `"+y` yanks to the
  clipboard in the editor. It uses `pbcopy`, `wl-copy`, `xclip`/`xsel` or
  `clip.exe` locally, and OSC 52 through the terminal over SSH (tmux and
  screen included).
- **Save logs** (`ctrl+s` in a logs tab): everything received, with
  timestamps and the pod and container of each line, to a file.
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
  - **Argo CD**: applications by sync and health, what needs attention and why,
    the resources of an application; sync (also with prune, or as a dry run),
    refresh and hard refresh, without logging in to Argo CD. The differences
    with the source need the `argocd` CLI; without it, the resources out of
    sync are listed.
  - **cert-manager**: certificates by expiry, issuer health.
  - **External Secrets**: what is not synced, store health, force sync.
  - **LINSTOR** (Piraeus): nodes, storage pool usage, DRBD replicas by
    claim with what is degraded, volume snapshots, Piraeus operator
    objects. Reads the LINSTOR controller API (port 3370) through the API
    server.
  - **Databases**: CloudNativePG, Percona (MongoDB, XtraDB, MySQL), MariaDB,
    Zalando Postgres, Oracle MySQL, MongoDB Community and Dragonfly in one
    list: state, ready members, version, latest backup and failures, operator
    objects (users, grants) that are not ready. `Q` opens a database's
    client.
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
  - **Kyverno**: policies (ClusterPolicy, Policy and the CEL policies of
    `policies.kyverno.io`) with their mode (Audit, Enforce or both), rules
    and readiness; the Kyverno controllers; policy report results
    (`wgpolicyk8s.io` or `openreports.io`): totals, the policies with
    violations, violations by namespace and every failing resource with the
    rule's message; policy exceptions; generate/mutate update requests that
    failed. `K` on any object shows the results about it; `F` on a policy
    switches it between Audit and Enforce (with a confirmation); a result
    opens a menu to describe the resource, open the policy or create a
    PolicyException for it in the editor. When Kyverno refuses an edit, the
    editor lists the policy rules that blocked it.
  - **Prometheus alerts**: firing alerts from Alertmanager by severity.
  - **OpenCost**: cost by namespace, controller, pod or node over 1, 7 or
    30 days.
- **Port-forwards** to pods, services and workloads, listed in their own tab
  (open in the browser, stop). They connect again by themselves, on the same
  local port, when the pod is replaced, and are opened again the next time
  you connect to that context, until you stop them.
- **Automatic refresh** of the overview, dashboards, charts, Helm releases and
  top views: the *auto* button (or `i`) sets how often, or turns it off, and
  the choice is kept.
- **Your own commands** on objects, from the configuration; see
  [Custom commands](#custom-commands).
- **Mouse support**: click in the sidebar to open, click/double click/right
  click rows (actions menu), click column headers to sort, click and middle
  click tabs, click the toolbar buttons and the context/namespace selectors,
  wheel everywhere. Mouse events are forwarded to programs in shells that ask
  for them.
- **Exec credential plugins** (`kubectl oidc-login`, `aws eks get-token`,
  ...): before connecting, Periscope hands the terminal to the plugin, so
  a browser login or a prompt works; then the TUI comes back.
- **Session restore**: the last context, and for each context its namespace
  and open tabs (lists, dashboards, top views), its port-forwards, plus the sort order and
  width of each kind of list and how the logs are shown, are kept in `~/.config/kscope/state.json`
  (`$XDG_CONFIG_HOME/kscope` when set, `%AppData%\kscope` on Windows;
  `KSCOPE_STATE` sets another path).
  `--context`, `-n` and `-A` win over it; `--no-state` ignores it.
- **Read-only mode** (`--read-only`) disables everything that changes the
  cluster: safe for production clusters.
- **RBAC-aware**: Periscope asks the API server what you may do
  (SelfSubjectAccessReview, cached per connection) and disables the actions
  you are not allowed to run, with the reason, instead of failing after the
  confirmation.
- **Kubeconfig manager** (sidebar *Contexts*, or `c` → *Manage contexts*):
  every context with its cluster, server, user, authentication, default
  namespace and file, and what is wrong with it (missing cluster or user,
  expired or expiring client certificate, exec plugin not installed).
  Switch to a context, make it the kubeconfig's current one, set its default
  namespace, rename it, duplicate it (with copies of its cluster and user,
  so the copy can be changed without touching the original), edit its
  file in `$EDITOR` (after a backup), delete it (with its cluster and user when nothing
  else uses them), export it as a self-contained file, import the contexts
  of another kubeconfig (names already taken get a suffix, identical
  clusters and users are reused, certificate files are embedded), and remove
  the clusters and users no context uses. `I` imports the kubeconfig of
  another machine over SSH (`[user@]host[:path]`, with the system's `ssh`,
  so `~/.ssh/config` applies): without a path it takes `~/.kube/config` or
  the k3s, rke2, kubeadm or microk8s one, with `sudo` when the file is
  root's (asking for its password on the terminal). A lone context is named
  after the host. A server on the host's loopback (`https://127.0.0.1:6443`)
  becomes the host's address when the API server answers there with a
  certificate that fits (setting `tls-server-name` if it only fits the old
  name); when it does not, the server is left alone and Periscope offers to
  put the context behind an SSH bastion through the same host. It works without a connection, so
  a broken context can be fixed from Periscope. With `KUBECONFIG=a:b:c`
  every change goes to the file the entry comes from; each file is backed up
  first (`<file>.kscope-<time>.bak`, the last 10 are kept), and a change is
  refused if the file was modified meanwhile. Comments in the file are not
  kept, as with `kubectl config`. Credentials are never shown.
- **SSH bastions** with
  [kubectl-bastion](https://github.com/dedo1911/kubectl-bastion), when it
  is installed: the contexts view shows which contexts go through a jump
  host, the hops, the original authentication behind them and whether the
  tunnel is open; `b` puts a context behind a bastion (or changes its
  hops), `T` opens the tunnel with the terminal (for a passphrase or a host
  key), `t` closes it, `B` takes the context out from behind the bastion.
  Changing the connected context reconnects to it. The top bar marks a
  context behind a bastion with ⇄. Port-forwards use WebSockets (falling
  back to SPDY), so they work through the bastion's SOCKS5 proxy too. When
  the tunnel needs a passphrase after Periscope has started, open it with
  `T`: in the background ssh can only use ssh-agent.
- **kubectl plugins** (sidebar *Plugins*): one list of the plugins krew
  installed and of every other `kubectl-*` executable on the `PATH` (what
  `kubectl plugin list` shows), with source, version, description, the
  command they add and what is wrong (an update in the krew index, a plugin
  shadowing another one with the same name, a file that is not
  executable). `i` adds the plugins of the krew indexes (custom indexes
  included) not installed yet; `I` installs, `U` upgrades, `u` upgrades all,
  `ctrl+d` uninstalls and `R` updates the indexes, running krew with its
  output in a tab. Versions come from krew's local index: when it is
  older than a day, the view runs `krew update` in the background first
  (the title says when the index was last updated). Works without a
  cluster.
- **Configuration** (`~/.config/kscope/config.yaml`): color theme (`default`,
  `light`, `mono`, or any color overridden), key bindings, the images used
  for debugging; see [Configuration](#configuration).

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
| `--read-only` | disable every action that changes the cluster (edit, delete, scale, restart, drain, shells, debug…) |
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
| Lists | `enter` describe (on a namespace: use it; on a CRD: list it) · `a` or right click: actions · `d` describe · `y` YAML · `e` edit · `E` edit in `$EDITOR` · `N` new · `Y` duplicate · `l` logs · `s` shell · `b` debug container · `f` port-forward · `S` scale · `R` restart · `h` rollout history/undo · `i` change image · `F` files · `Q` database client · `v` events · `r` related objects · `ctrl+y` copy the name · `ctrl+d` delete · `/` filter · `w` wide · `←→` scroll sideways · `o`/`O` sort |
| Marked rows | `space` mark · `ctrl+a` all · `ctrl+d` delete · `R` restart · `S` scale · `C`/`U` cordon/uncordon · `a` menu · `esc` unmark |
| Files | `enter` open · `e` edit · `E` edit in `$EDITOR` · `backspace` up · `d` download · `u` upload · `+` new directory · `ctrl+d` delete · `ctrl+y` copy the path · `r` refresh |
| Nodes | `C`/`U` cordon/uncordon · `D` drain · `s` root shell on the node · `T` top pods |
| CronJobs, Secrets | cronjob: `t` run now · `S`/`U` suspend/resume · secret: `D` decoded data (`s` shows/hides the values) |
| Kyverno | `K` on any object: its policy results · `F` on a policy: Audit ⇄ Enforce |
| Flux, ESO, KEDA objects | `R` reconcile / force sync · `S` suspend / pause · `U` resume |
| Argo CD applications | `enter` open · `R` sync · `u` refresh · `U` hard refresh · `=` differences |
| Dashboards, charts, top | `r` refresh now · `i` interval of the automatic refresh |
| Helm releases | `enter` summary · `v` values · `y` manifest · `h` history · `R` rollback · `ctrl+d` uninstall |
| Editor (YAML, edit, new) | vim keys · `K` explain the field · `ctrl+space` complete · `:w` show the diff and apply · `:w!` apply · `:diff` diff only · `:check` dry run · `"+y` yank to the clipboard · `:clip` copy the last yank · `:q`/`:q!` close · `:e!` reload · `:edit` edit a view · `ctrl+g` then a Periscope key |
| Editor with micro keys | `shift`+arrows select · `ctrl+a` select all · `ctrl+s` show the diff and apply · `ctrl+q` close (twice: discard) · `ctrl+c`/`ctrl+x`/`ctrl+v` copy, cut, paste (the line without a selection) · `ctrl+z`/`ctrl+y` undo, redo · `ctrl+k` cut the line · `ctrl+d` duplicate · `alt+↑↓` move the lines · `ctrl+←→` words · `ctrl+f` find · `ctrl+n`/`ctrl+p` next/previous match · `ctrl+e` command (`check`, `diff`, `w!`, `e!`, `edit`) · `ctrl+l` go to line · `f1` explain · `ctrl+space` complete · `ctrl+g` then a Periscope key |
| Describe, logs | `/` search · `n`/`N` next/previous match · `w` wrap · `←→` scroll sideways · `ctrl+y` copy (the matching lines while searching) |
| Logs | `&` filter the lines · `J` readable JSON · `p` pick pods (workloads) · `c` container · `f` follow · `t` timestamps · `v` previous containers · `r` restart streams · `ctrl+s` save to a file |
| Related objects | `enter` open · `r` the relations of the selected object · `a` actions · `R` reload |
| Plugins | `enter` info · `I` install · `U` upgrade · `u` upgrade all · `ctrl+d` uninstall · `i` show the krew index · `R` krew update · `ctrl+y` copy the command |
| Contexts (kubeconfig) | `enter` switch to it · `u` make current · `s` default namespace · `R` rename · `D` duplicate · `E` edit the file in `$EDITOR` · `ctrl+d` delete · `X` export · `i` import · `I` import over SSH · `C` clean up · `y` view (redacted) · with kubectl-bastion: `b` bastion hops · `T`/`t` open/close the tunnel · `B` remove the bastion |
| Shell | every key goes to the container; `ctrl+g` introduces a command: `ctrl+g s` sidebar, `ctrl+g x` close, `ctrl+g u` scroll history, `ctrl+g ?` help |

## Configuration

Periscope reads `config.yaml` next to its state file
(`~/.config/kscope/config.yaml`, `$XDG_CONFIG_HOME/kscope/config.yaml`,
`%AppData%\kscope\config.yaml` on Windows), or the file named by
`KSCOPE_CONFIG`. Every setting is optional; an error in the file is shown in
the status bar and the defaults are used.

```yaml
theme:
  name: default          # default, light (light terminals) or mono (terminal colors only)
  accent: "#ff8800"      # override any color: ANSI 256 number or #rrggbb
  # dim, border, ok, error, warning, key, text, onAccent, bar, barText,
  # surface, tab, section, buttonOn, string, number, anchor, lineNumber,
  # match, diffAdd, diffDelete, diffHunk, podColors: [...]

keys:                    # command or action → key(s); "none" removes the key
  logs: L
  delete: ctrl+x, delete
  quit: ctrl+q

debugImage: nicolaka/netshoot   # ephemeral debug containers (default busybox:1.37)
nodeShellImage: busybox:1.37    # node shells (needs nsenter)
nodeShellNamespace: default     # where node shell pods are started
confirmApply: true              # :w shows the diff and asks before applying
editorKeys: micro               # vim (default) or micro: an editor without modes
filesImage: busybox:1.37        # helper pods that read a persistent volume claim
```

### Custom commands

```yaml
commands:
  - name: Stern
    key: ctrl+t                 # optional: without it, only in the actions menu
    resources: [pods, deploy]   # plural, kind, short name or ID; none: every resource
    command: stern -n "$NAMESPACE" "$NAME" --context "$CONTEXT"
  - name: Image digests
    resources: [pods]
    command: kubectl --context "$CONTEXT" -n "$NAMESPACE" get pod "$NAME" -o jsonpath='{..imageID}'
    output: tab                 # show the output in a tab (default: terminal)
    readOnly: true              # it changes nothing: allowed with --read-only
    confirm: false              # true asks before running it
```

A command runs with `sh -c` (PowerShell on Windows, where the variables are
`$env:NAME`...) on your machine and gets the object in the environment:
`NAME`, `NAMESPACE`, `CONTEXT`, `KIND`, `RESOURCE`, `GROUP`, `VERSION`,
`OBJECT_UID`. Quote the variables, as in any shell script. Its key wins over
the built-in action with the same key.

Global commands: `quit`, `help`, `focus`, `toggle-sidebar`, `prev-tab`,
`next-tab`, `close-tab`, `goto`, `context`, `namespace`, `all-namespaces`,
`port-forwards`, `reload`.
Actions on objects: `describe`, `yaml`, `edit`, `edit-external`, `duplicate`,
`delete`, `logs`, `shell`, `debug`, `port-forward`, `metrics`, `top-pods`,
`events`, `related`, `copy`, `scale`, `restart`, `history`, `cordon`,
`uncordon`, `drain`, `node-shell`, `trigger`, `suspend`, `resume`,
`reconcile`, `sync`, `backup`, `decode`, `files`, `set-image`, `db-client`,
`file-edit`, `file-edit-external`, `file-download`, `file-delete`,
`argo-sync`, `argo-refresh`, `argo-hard-refresh`, `argo-diff`, `vm-start`, `vm-stop`,
`vm-restart`; in the contexts view: `switch-context`, `use-context`,
`context-namespace`, `rename-context`, `export-context`, `delete-context`,
`bastion-add`, `bastion-connect`, `bastion-stop`, `bastion-remove`;
Kyverno: `policy-reports`, `policy-mode`; plugins: `plugin-info`,
`plugin-install`, `plugin-upgrade`, `plugin-homepage`, `plugin-uninstall`.

## Building

```bash
go build -o kscope ./cmd/kscope
go test ./...
```

Releases are built by GoReleaser when a `v*` tag is pushed; the Homebrew cask
in `Casks/` is updated by the release job.

## License

Copyright (C) 2026 Dario Emerson and the Periscope contributors.

Periscope is free software under the [GNU Affero General Public License
v3](LICENSE), with the additional terms in [NOTICE](NOTICE). In short: you may
use, change and redistribute it, also commercially. If you distribute it, or
let others use a modified version over a network, you must give them its source
code under the same license, and the attribution to Periscope must stay. The
license texts are what counts, not this summary.

Contributions are accepted under the same license. The licenses of the
libraries it includes are in `THIRD_PARTY_NOTICES`, in every release archive.

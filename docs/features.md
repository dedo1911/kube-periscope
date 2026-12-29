# Features

Everything Periscope does. The keys are in [keys.md](keys.md), the settings in
[configuration.md](configuration.md).

## Finding out what is wrong

- **Overview of a pod or workload** (`enter`): one page that answers "why does
  it not work?". The *Diagnosis* names the cause, worst first: a container that
  keeps crashing with its last exit code and what it means, OOMKilled with the
  memory limit, an image that cannot be pulled, a failing probe, why a pod is
  not scheduled, a volume that cannot be mounted, config maps, secrets, keys
  and claims that do not exist, a quota that stops new pods. The same problem
  in several pods is listed once. Below are the last lines the container wrote
  before it died, the containers with their usage against requests and limits,
  the pods, and the events. `enter` on a line opens it, `l` and `s` on a pod
  open its logs and a shell, and every key of the lists works here too. `d`
  is still kubectl's describe, here and in the lists. `enter` opens the
  overview of any other object too, also with `V`.
- **What changed?** On a deployment, statefulset or daemonset, and on their
  pods, the overview tells when the current revision was rolled out and what
  differs from the previous one: images first, then variables (only their
  names), resources, probes, command and volumes. It says when the problems
  started after the rollout: a hint, not a proof. It also lists the config maps
  and secrets updated after the pods started, which may still use the old
  values. `enter` opens the full diff, which does show the values written in
  the pod template, or the rollout history to undo it.
- **Overview of a service or ingress** (`enter`): why "the pods are green but the
  service does not answer". For a service: a selector that matches no pods,
  pods that are not ready and why, a target port the containers do not have, a
  load balancer without an address, and its endpoints. For an ingress:
  services, ports and TLS secrets that do not exist, services with no ready
  endpoints, certificates that expired, expire soon or do not fit the hosts, a
  missing class, and where every host and path goes. What you may not read is
  listed as "not checked".
- **Stuck in Terminating**: the overview shows which finalizers hold the
  object and what each one waits for, the pods that still use a claim, and
  what is left in a namespace. `enter` on a finalizer removes it, after
  explaining what may be left behind; a pod can be force deleted. `enter` on
  any object being deleted opens the overview.
- **Related objects** (`r`): owners up to the top, what the object owns down
  to its pods, the services selecting it or the pods it selects, the config
  maps, secrets, claims and service account it uses, who uses a config map
  or secret, ingresses routing to a service, the node a pod runs on, the PV
  of a claim, HPAs; every line can be opened or acted on.
- **Allowed traffic** (`t` on a pod or workload): who can reach it and what it
  can reach by the network policies, in plain words, with what each rule
  matches right now. It warns about the usual mistakes, such as DNS left out of
  the outgoing rules. The policies of Cilium, Calico, Antrea and the
  AdminNetworkPolicy are not evaluated: when some may apply, the page names
  them and says that the answer is incomplete.
- **Incident report** (`X`, or *report* in an overview): one Markdown document
  for an issue or a chat, with the diagnosis, what the last rollout changed,
  containers, pods, endpoints or routes, the latest events and the last output
  of what crashed. It opens in a tab to be read first; then `ctrl+y` copies it,
  `ctrl+s` saves it and `L` leaves the logs out. Periscope sends it nowhere. It
  never takes the data of secrets, the values of variables, annotations, the
  address of the API server or your user. What looks like a credential in logs
  and messages is replaced with `[REDACTED]` and counted, but some can be
  missed: **read the report before sharing it**. Names of contexts, nodes and
  hosts, and pod addresses, stay in it.
- **Events of one object** (`v`): a live list of just its events.

## Browsing

- **Lens-like layout**: a sidebar with the resources grouped as in Lens
  (Cluster, Workloads, Config, Network, Storage, Access Control, Custom
  Resources, Other) and tabs for lists, YAML, describe, logs, shells and
  port-forwards. The context and namespace are switched from the top bar.
- **Live lists** of any resource, built-in or custom: the same columns as
  `kubectl get` (server-side tables, so CRDs show their own printer columns),
  updated row by row through watches, also in large clusters; lists you may
  not watch are read again every few seconds. Sort by any column, filter
  (words, `!word`, `~regex`, `l:app=web` for labels), wide mode, rows colored
  by status, CPU and memory from metrics-server for pods and nodes, space for
  volumes (see [Metrics](#metrics)). In the
  pod list READY is a square per container: green running, red failed, gray
  terminated, yellow starting or not ready.
- **Several objects at once**: mark rows with `space` (`ctrl+a`: all the rows
  shown), then delete, restart, scale, cordon or uncordon them together. The
  confirmation lists them, and a tab shows how each one went.
- **Custom resources**: every CRD is discovered and listed under its API
  group; `ctrl+r` picks up CRDs installed while Periscope is running.
- **Describe** (kubectl's own describers) and **YAML** views, with search,
  wrapping and syntax coloring.
- **Neat YAML** (`ctrl+t` or `:neat` in the YAML view): the object as its
  author would write it, without the status, what the server and the
  controllers add, and the fields of the common kinds left at their default,
  like [kubectl-neat](https://github.com/itaysk/kubectl-neat) but built in. The
  choice is kept for the next objects. It is only for viewing: `:edit` goes
  back to the whole object.
- **Copy** (`ctrl+y`): the name of the selected object; in YAML, describe and
  logs, the text (or only the lines matching the search). `"+y` yanks to the
  clipboard in the editor. It uses `pbcopy`, `wl-copy`, `xclip`/`xsel` or
  `clip.exe` locally, and OSC 52 through the terminal over SSH (tmux and
  screen included).
- **Mouse support**: click in the sidebar to open, click/double click/right
  click rows (actions menu), click column headers to sort, click and middle
  click tabs, click the toolbar buttons and the context/namespace selectors,
  wheel everywhere. Mouse events are forwarded to programs in shells that ask
  for them.

## Logs

- **Logs, stern-style**: the logs of a deployment, statefulset, daemonset,
  replicaset, job or service aggregate all its pods and containers in one tab,
  in time order, each line prefixed with its (colored) pod. Pick any subset of
  pods; while "all pods" is selected, new pods (a rollout, a scale-up) join
  automatically, and streams reconnect after container restarts. Follow,
  timestamps, previous containers, container filter and search; `&` shows
  only the lines matching a filter and `J` makes JSON lines readable. Wrap,
  timestamps and JSON stay as you last set them.
- **How far back** (`T` in a logs tab): the last 1000 lines of each container
  (default), the last 5 minutes to 7 days, everything, or a time you type
  (`90m`, `3d`).
- **Past logs from Loki** (`L` on a pod, a workload or a namespace, `H` in a
  logs tab): the logs of pods that no longer exist, or older than what the
  nodes keep. On a namespace it lists every pod with logs in the last 7 days.
  Loki is found among the cluster's services and read through the API server,
  without a port-forward; see [Past logs](configuration.md#past-logs-loki).
- **Save logs** (`ctrl+s` in a logs tab): everything received, with
  timestamps and the pod and container of each line, to a file.

## Working inside pods and nodes

- **Shell** into containers in a tab (a real terminal emulator: colors,
  full-screen programs, mouse, 10,000 lines of scrollback), without needing
  `kubectl`.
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
- **Port-forwards** to pods, services and workloads, listed in their own tab
  (open in the browser, stop). They connect again by themselves, on the same
  local port, when the pod is replaced, and are opened again the next time
  you connect to that context, until you stop them.

## Changing things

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
  emptyDir data), and the PodDisruptionBudgets that will hold pods back: those
  that allow no eviction now, or never will, and the pods covered by more than
  one, which are always refused. Progress is shown live in a tab.
- **Rollout history and undo** (`h`) for deployments, statefulsets and
  daemonsets: revisions with their images and change cause; pick one to see
  what changes in the pod template, then roll back to it.
- **Pause and resume the rollouts** of a deployment (`z`).
- **Resize a persistent volume claim** (`S`), when its storage class lets
  volumes grow.
- **Change an image** (`i`) of a deployment, statefulset, daemonset or cron job
  without editing its YAML.
- **CronJobs**: run now (`t`, creates a job from the template), suspend and
  resume (`S`/`U`).
- **Secrets decoded** (`D` on a secret): the data decoded from base64,
  multi-line values as blocks, binary values flagged; values stay hidden
  until `s` reveals them. `e` there (or `M` in the list) **edits the decoded
  values** as plain text: they are encoded when you save, only the keys you
  changed are written, and a secret changed meanwhile is not overwritten
  without asking. Binary values are left as they are.

## Staying safe

- **Read-only mode** (`--read-only`) disables everything that changes the
  cluster: safe for production clusters.
- **Protected contexts**: rules in the configuration make the contexts whose
  name matches (`*prod*`) read-only, color the top bar, or ask to type the
  name of the object instead of `y`; see
  [Protected contexts](configuration.md#protected-contexts).
- **RBAC-aware**: Periscope asks the API server what you may do
  (SelfSubjectAccessReview, cached per connection) and disables the actions
  you are not allowed to run, with the reason, instead of failing after the
  confirmation.
- **Who can…** (sidebar *Access Control*, or `:`): who may `delete pods`, `get
  secrets db-password` or `create pods/exec`, in the namespace shown or
  everywhere, and through which role and binding.
- **Permissions** (sidebar *Access Control*, or `:`): every user, group and
  service account with a role, the most dangerous first, with the worst thing
  it may do, where, and the binding to restrict. `enter` shows all its rules.
  The components of Kubernetes are listed apart. It shows what is granted, not
  what is used.
- **Permissions of a service account** (`p`): its roles, those of the groups
  it is in, every rule, and which ones are dangerous (reading secrets,
  becoming someone else, giving itself any role).

## Metrics

- **Metrics charts** for pods, workloads (deployment, statefulset,
  daemonset, replicaset, job) and nodes: CPU, memory, network in/out and disk
  read/write. With Prometheus (found automatically and queried through the
  API server, no port-forward) the charts show up to 7 days of history;
  without it, CPU, memory and network are sampled live from the kubelet.
- **Metrics endpoint** (`p` on a pod, workload, service, ServiceMonitor or
  PodMonitor): what the application exposes on `/metrics`, read from the pod
  itself, so it works without Prometheus.
  - The endpoints are those of the ServiceMonitors and PodMonitors that select
    the pods, then the `prometheus.io/*` annotations, then the ports with a
    name such as `metrics`. `p` picks another one, or takes a `port/path`.
  - For a monitor, the notes (`v`) say why something is not an endpoint: no
    service with those labels, a port that does not exist, no running pod.
  - Each metric has its type, series, value and, for what only grows, the rate
    since the previous read. `enter` shows the series with a column for each
    label, and the average and the estimated p50, p95 and p99 of histograms,
    since the process started.
  - As long as the tab is open, also in the background, every read is kept in
    memory: *Trend* shows how each metric went since then, and `t` (or `enter`
    on a series) opens its chart. Counters are charted as a rate and as a
    value, gauges as a value, histograms and summaries as observations per
    second and their average between the reads. `t` on a metric compares the
    series that pass the filter, up to the 8 largest. A failed read is a gap.
    When there are too many samples the older ones are thinned out, so the
    chart always goes back to the first read. Closing the tab, or choosing
    another endpoint, forgets them; so does a pod that is replaced.
  - The filter also looks into the labels: `code=500` leaves the series with
    it, and the values are those of what is left. Sort by *Series* to find the
    metrics with too many. Up to 2000 series of a metric are listed.
  - It goes through the API server (`pods/proxy` permission) and, when that
    does not reach the pod, through a port-forward. The certificate of an
    https endpoint is not checked. Endpoints that want credentials are not
    supported yet.
  - It shows what the pod exposes: Prometheus may store other names and labels,
    after the relabelings of the monitor. At most 64 MiB are read.
- **Top Pods** (optionally on one node) and **Top Nodes**: usage against
  limits and allocatable, requests, pods per node, network and disk rates.
- **Space of the volumes**: the lists of persistent volume claims and
  persistent volumes show the space used, available and in percent (and the
  inodes in wide mode), yellow from 75% and red from 90%; the overview of each
  one shows it too. No plugin is needed: the numbers come from the kubelets,
  which needs the `nodes/proxy` permission. Only volumes mounted by a running
  pod have them, and some drivers (hostPath, for one) do not measure them. On a
  shared filesystem such as NFS they are those of the whole filesystem.
- **Images** (sidebar *Cluster*, or `:`): the images on the nodes, in use or
  not, with their size, the pods and the nodes, and the space they take in
  total; `enter` shows who uses one and where, `b` the space on each node, `u`
  only those in use, unused or outdated. Nothing is removed. The `pause` image
  counts as referenced: the runtime starts it for every pod. A kubelet reports
  only its 50 largest images unless configured otherwise: the title says when
  a node does.
- **Outdated images** (`v` in Images): asks the registries, only when you do,
  whether the images in use have a newer version, and how far they are. Tags
  of the same kind are compared (`1.27-alpine` with `1.29-alpine`); for the
  newest one, and for a tag such as `latest`, whether it is another image now. The registries are read
  anonymously: private images are not compared.
- **Vulnerabilities of an image** (`t` in Images): runs
  [trivy](https://trivy.dev), which has to be installed, and shows what it
  finds by severity, with the installed version and the one that fixes it;
  `enter` shows the details. It downloads the image, with the credentials that
  docker has on this machine.
- **Suggestions for requests and limits** (`u` on a deployment, statefulset or
  daemonset): for each container what it has now, what it used in the last 7
  days over all the pods of the workload, and a value to use with the reason.
  A CPU limit is never suggested, and nothing is lowered with less than a day
  of data. It warns when an autoscaler targets the workload. *Edit with these
  values…* opens the editor with the values filled in: nothing is applied until
  you save, with the usual diff. It needs Prometheus with the container metrics
  (cAdvisor); OOM kills also need kube-state-metrics.
- **API deprecations** (sidebar *Cluster*, or `:`): what may break when the
  cluster is upgraded. The deprecated Kubernetes APIs still in use, grouped by
  the release that removes them, with the replacement. It reads the manifests
  of the Helm releases, the versions that clients wrote the objects with, and
  the API server's metric of deprecated requests, and says which of them it
  could not read. `r` reads again.
- **Overview** dashboard: capacity, nodes (CPU and memory in use, requested
  and limits, for each one and in total), pods with problems, workloads not
  available, recent warning events, firing alerts.
- **Automatic refresh** of the overview, dashboards, charts, Helm releases and
  top views: the *auto* button (or `i`) sets how often, or turns it off, and
  the choice is kept.

## Extensions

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
    and ScrapeConfig, monitors without targets, rules failing to evaluate. `p`
    on a monitor reads its endpoints, or says why it has none.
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

## Contexts, plugins and settings

- **Exec credential plugins** (`kubectl oidc-login`, `aws eks get-token`,
  ...): before connecting, Periscope hands the terminal to the plugin, so
  a browser login or a prompt works; then the TUI comes back.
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
- **Session restore**: the last context, and for each context its namespace
  and open tabs (lists, dashboards, top views), its port-forwards, plus the sort order and
  width of each kind of list and how the logs are shown, are kept in `~/.config/kscope/state.json`
  (`$XDG_CONFIG_HOME/kscope` when set, `%AppData%\kscope` on Windows;
  `KSCOPE_STATE` sets another path).
  `--context`, `-n` and `-A` win over it; `--no-state` ignores it.
- **Your own commands** on objects, from the configuration; see
  [Custom commands](configuration.md#custom-commands).
- **Configuration** (`~/.config/kscope/config.yaml`): color theme (`default`,
  `light`, `mono`, or any color overridden), key bindings, the images used
  for debugging; see [configuration.md](configuration.md).

# Configuration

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

contexts:                       # see Protected contexts
  - {match: "*prod*", readOnly: true, color: "#b00020"}
loki:                           # see Past logs
  service: monitoring/loki-gateway:80
```

## Protected contexts

```yaml
contexts:
  - match: "*prod*"       # the context's name: * is any text, ? one character
    color: "#b00020"      # of the top bar: an ANSI 256 number or #rrggbb
    confirmName: true     # type the object's name to confirm, not just y
  - match: "*-prod-eu"
    readOnly: true        # as --read-only, for these contexts only
```

Upper and lower case are the same. When several rules match, a protection is
on if any of them sets it, and the first color wins. `confirmName` applies to
what changes the cluster: deleting, scaling, restarting, rolling back, changing
an image, draining, and saving an object in the editor. If the file has an
error and contains `contexts`, every context is read-only until it is fixed: a
typo must not leave production unprotected.

## Past logs (Loki)

Loki is looked for among the cluster's services (`loki-gateway`, or a `loki`
service on port 3100). To choose one, or for a Loki with several tenants:

```yaml
loki:
  service: monitoring/loki-gateway:80   # namespace/service:port, or KSCOPE_LOKI
  tenant: team-a                        # sent as X-Scope-OrgID
  labels: {namespace: namespace, pod: pod, container: container}
```

The label names of Promtail, Alloy, Fluent Bit and the OpenTelemetry collector
are recognized; set `labels` only when yours are different. The user needs
`services/proxy` on that service. At most the last 20,000 lines of the time
chosen are read.

## Custom commands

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
`delete`, `logs`, `shell`, `debug`, `port-forward`, `metrics`, `metrics-endpoint`, `top-pods`,
`events`, `related`, `copy`, `scale`, `restart`, `history`, `pause`, `resize`, `overview`,
`force-delete`, `edit-decoded`, `past-logs`, `permissions`, `network-access`, `sizing`, `report`, `scan`, `cordon`,
`uncordon`, `drain`, `node-shell`, `trigger`, `suspend`, `resume`,
`reconcile`, `sync`, `backup`, `decode`, `files`, `set-image`, `db-client`,
`file-edit`, `file-edit-external`, `file-download`, `file-delete`,
`argo-sync`, `argo-refresh`, `argo-hard-refresh`, `argo-diff`, `vm-start`, `vm-stop`,
`vm-restart`; in the contexts view: `switch-context`, `use-context`,
`context-namespace`, `rename-context`, `export-context`, `delete-context`,
`bastion-add`, `bastion-connect`, `bastion-stop`, `bastion-remove`;
Kyverno: `policy-reports`, `policy-mode`; plugins: `plugin-info`,
`plugin-install`, `plugin-upgrade`, `plugin-homepage`, `plugin-uninstall`.

## Command line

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

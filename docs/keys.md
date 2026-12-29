# Keys

Press `?` inside Periscope for the full list.

| Where | Keys |
| --- | --- |
| Everywhere | `tab`/`esc` sidebar ⇄ tabs · `:` go to any resource · `c` context · `n` namespace · `A` all namespaces · `1`–`9` tabs · `[` `]` previous/next tab · `x` close tab · `P` port-forwards · `ctrl+b` hide sidebar · `q` quit |
| Sidebar | `↑↓` move · `←→` collapse/expand · `enter` open · `o` open in a new tab · `/` filter |
| Overview & extensions | sidebar *Cluster* → Overview, Top Nodes, Top Pods, Images · sidebar *Extensions* · `:` lists them too |
| Metrics | `M` on a pod, workload or node · `-`/`+` time range · `T` on a node: its top pods |
| Metrics endpoint | `p` on a pod, workload, service, ServiceMonitor or PodMonitor · then `enter` series of a metric, and again the chart of one · `t` chart of a metric · `esc` back · `/` filter (names, help, `label=value`) · `o`/`O` sort · `p` another endpoint, or type `port/path` · `v` notes · `ctrl+y` copy the name |
| Lists | `enter` overview (on a namespace: use it; on a CRD: list it) · `V` overview · `a` or right click: actions · `d` describe · `y` YAML · `e` edit · `E` edit in `$EDITOR` · `N` new · `Y` duplicate · `l` logs · `s` shell · `b` debug container · `f` port-forward · `S` scale · `R` restart · `h` rollout history/undo · `i` change image · `z` pause/resume rollouts · `F` files · `Q` database client · `v` events · `r` related objects · `t` allowed traffic (pods, workloads) · `u` suggested requests and limits · `X` incident report · `ctrl+y` copy the name · `ctrl+d` delete · `/` filter · `w` wide · `←→` scroll sideways · `o`/`O` sort |
| Overview of an object | `↑↓` select a line · `enter` open it · `l`/`s` on a pod: its logs, a shell · `d` describe · every key of the lists · `ctrl+r` refresh |
| Marked rows | `space` mark · `ctrl+a` all · `ctrl+d` delete · `R` restart · `S` scale · `C`/`U` cordon/uncordon · `a` menu · `esc` unmark |
| Files | `enter` open · `e` edit · `E` edit in `$EDITOR` · `backspace` up · `d` download · `u` upload · `+` new directory · `ctrl+d` delete · `ctrl+y` copy the path · `r` refresh |
| Nodes | `C`/`U` cordon/uncordon · `D` drain · `s` root shell on the node · `T` top pods |
| CronJobs, Secrets | cronjob: `t` run now · `S`/`U` suspend/resume · secret: `D` decoded data (`s` shows/hides the values, `e` edits them) · `M` edit the decoded values |
| Claims, service accounts | claim: `S` resize · `F` files · service account: `p` permissions |
| Kyverno | `K` on any object: its policy results · `F` on a policy: Audit ⇄ Enforce |
| Flux, ESO, KEDA objects | `R` reconcile / force sync · `S` suspend / pause · `U` resume |
| Argo CD applications | `enter` open · `R` sync · `u` refresh · `U` hard refresh · `=` differences |
| Incident report | `ctrl+y` copy · `ctrl+s` save to a file · `L` with or without the logs · `r` read again · `/` search · `w` wrap |
| API deprecations | `enter` open the object or the Helm release · `o` on a Helm line: the object · `r` read again |
| Dashboards, charts, top | `r` refresh now · `i` interval of the automatic refresh |
| Helm releases | `enter` summary · `v` values · `y` manifest · `h` history · `R` rollback · `ctrl+d` uninstall |
| Editor (YAML, edit, new) | vim keys · `K` explain the field · `ctrl+space` complete · `:w` show the diff and apply · `:w!` apply · `:diff` diff only · `:check` dry run · `"+y` yank to the clipboard · `:clip` copy the last yank · `:q`/`:q!` close · `:e!` reload · `:edit` edit a view · `ctrl+g` then a Periscope key |
| Images | `enter` who uses it and where · `t` scan with trivy · `v` check for newer versions · `u` all, in use, unused, outdated · `b` space on each node |
| YAML view | `ctrl+t` neat: hide the defaults, the status and what the server adds |
| Editor with micro keys | `shift`+arrows select · `ctrl+a` select all · `ctrl+s` show the diff and apply · `ctrl+q` close (twice: discard) · `ctrl+c`/`ctrl+x`/`ctrl+v` copy, cut, paste (the line without a selection) · `ctrl+z`/`ctrl+y` undo, redo · `ctrl+k` cut the line · `ctrl+d` duplicate · `alt+↑↓` move the lines · `ctrl+←→` words · `ctrl+f` find · `ctrl+n`/`ctrl+p` next/previous match · `ctrl+e` command (`check`, `diff`, `w!`, `e!`, `edit`) · `ctrl+l` go to line · `f1` explain · `ctrl+space` complete · `ctrl+g` then a Periscope key |
| Describe, logs | `/` search · `n`/`N` next/previous match · `w` wrap · `←→` scroll sideways · `ctrl+y` copy (the matching lines while searching) |
| Logs | `T` how far back · `H` past logs (Loki) · `&` filter the lines · `J` readable JSON · `p` pick pods (workloads) · `c` container · `f` follow · `t` timestamps · `v` previous containers · `r` restart streams · `ctrl+s` save to a file |
| Related objects | `enter` open · `r` the relations of the selected object · `a` actions · `R` reload |
| Plugins | `enter` info · `I` install · `U` upgrade · `u` upgrade all · `ctrl+d` uninstall · `i` show the krew index · `R` krew update · `ctrl+y` copy the command |
| Contexts (kubeconfig) | `enter` switch to it · `u` make current · `s` default namespace · `R` rename · `D` duplicate · `E` edit the file in `$EDITOR` · `ctrl+d` delete · `X` export · `i` import · `I` import over SSH · `C` clean up · `y` view (redacted) · with kubectl-bastion: `b` bastion hops · `T`/`t` open/close the tunnel · `B` remove the bastion |
| Shell | every key goes to the container; `ctrl+g` introduces a command: `ctrl+g s` sidebar, `ctrl+g x` close, `ctrl+g u` scroll history, `ctrl+g ?` help |

In a list, `L` on a pod, workload or namespace opens its past logs when the
cluster has Loki. Any key can be changed: see [configuration.md](configuration.md).

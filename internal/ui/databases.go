package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Databases: one overview for the common database operators (Percona,
// MariaDB, Zalando, Oracle MySQL, MongoDB Community, Dragonfly, CNPG):
// state, ready members, version, recent backups, objects not ready.

type dbState struct {
	healthy  bool
	state    string
	replicas string
	version  string
	note     string
}

type dbKind struct {
	group, kind, engine string
	eval                func(o map[string]any) dbState
}

func i64(o map[string]any, path ...string) int64 {
	v, _, _ := unstructured.NestedFieldNoCopy(o, path...)
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

func readyOf(o map[string]any, ready, size []string) string {
	return fmt.Sprintf("%d/%d", i64(o, ready...), i64(o, size...))
}

func imageTag(img string) string {
	if i := strings.LastIndex(img, ":"); i >= 0 && !strings.Contains(img[i:], "/") {
		return img[i+1:]
	}
	return ""
}

var dbKinds = []dbKind{
	{"postgresql.cnpg.io", "Cluster", "PostgreSQL (CNPG)", func(o map[string]any) dbState {
		ph := str(o, "status", "phase")
		return dbState{healthy: ph == "Cluster in healthy state", state: ph,
			replicas: readyOf(o, []string{"status", "readyInstances"}, []string{"status", "instances"}),
			version:  imageTag(str(o, "status", "image")), note: "primary " + str(o, "status", "currentPrimary")}
	}},
	{"acid.zalan.do", "postgresql", "PostgreSQL (Zalando)", func(o map[string]any) dbState {
		st := str(o, "status", "PostgresClusterStatus")
		return dbState{healthy: strings.EqualFold(st, "running"), state: st, replicas: fmt.Sprint(i64(o, "spec", "numberOfInstances")),
			version: str(o, "spec", "postgresql", "version")}
	}},
	{"psmdb.percona.com", "PerconaServerMongoDB", "MongoDB (Percona)", func(o map[string]any) dbState {
		s := dbState{state: str(o, "status", "state"), replicas: readyOf(o, []string{"status", "ready"}, []string{"status", "size"}),
			version: str(o, "status", "mongoVersion")}
		s.healthy = strings.EqualFold(s.state, "ready")
		var rs []string
		for name, v := range mapAt(o, "status", "replsets") {
			if m, ok := v.(map[string]any); ok {
				rs = append(rs, fmt.Sprintf("%s %d/%d", name, i64(m, "ready"), i64(m, "size")))
			}
		}
		sort.Strings(rs)
		s.note = strings.Join(rs, " ")
		if !s.healthy {
			s.note += "  " + str(o, "status", "message")
		}
		return s
	}},
	{"pxc.percona.com", "PerconaXtraDBCluster", "MySQL (Percona XtraDB)", func(o map[string]any) dbState {
		s := dbState{state: str(o, "status", "state"), replicas: readyOf(o, []string{"status", "pxc", "ready"}, []string{"status", "pxc", "size"}),
			version: str(o, "status", "pxc", "version")}
		s.healthy = strings.EqualFold(s.state, "ready")
		if !s.healthy {
			s.note = strings.Join(strs(o, "status", "messages"), " · ")
		}
		return s
	}},
	{"ps.percona.com", "PerconaServerMySQL", "MySQL (Percona)", func(o map[string]any) dbState {
		s := dbState{state: str(o, "status", "state"), replicas: readyOf(o, []string{"status", "mysql", "ready"}, []string{"status", "mysql", "size"}),
			version: str(o, "status", "mysql", "version")}
		s.healthy = strings.EqualFold(s.state, "ready")
		return s
	}},
	{"mysql.oracle.com", "InnoDBCluster", "MySQL (Oracle InnoDB)", func(o map[string]any) dbState {
		st := str(o, "status", "cluster", "status")
		return dbState{healthy: strings.EqualFold(st, "online"), state: st,
			replicas: fmt.Sprintf("%d/%d", i64(o, "status", "cluster", "onlineInstances"), i64(o, "spec", "instances")),
			version:  str(o, "spec", "version")}
	}},
	{"k8s.mariadb.com", "MariaDB", "MariaDB", func(o map[string]any) dbState {
		st, reason, msg, _ := kube.Condition(o, "Ready")
		s := dbState{healthy: st == "True", state: reason, replicas: fmt.Sprint(max(i64(o, "spec", "replicas"), 1)),
			version: imageTag(str(o, "spec", "image"))}
		if p := str(o, "status", "currentPrimary"); p != "" {
			s.note = "primary " + p
		}
		if !s.healthy {
			s.note += "  " + msg
		}
		return s
	}},
	{"mongodbcommunity.mongodb.com", "MongoDBCommunity", "MongoDB (Community)", func(o map[string]any) dbState {
		ph := str(o, "status", "phase")
		return dbState{healthy: strings.EqualFold(ph, "running"), state: ph,
			replicas: fmt.Sprintf("%d/%d", i64(o, "status", "currentMongoDBMembers"), i64(o, "spec", "members")),
			version:  str(o, "status", "version"), note: str(o, "status", "message")}
	}},
	{"dragonflydb.io", "Dragonfly", "Dragonfly", func(o map[string]any) dbState {
		ph := str(o, "status", "phase")
		return dbState{healthy: strings.EqualFold(ph, "ready"), state: ph, replicas: fmt.Sprint(i64(o, "spec", "replicas")), version: imageTag(str(o, "spec", "image"))}
	}},
}

// dbBackupKinds: how each operator reports a backup's outcome.
var dbBackupKinds = []struct {
	group, kind string
	outcome     func(o map[string]any) (state string, ok, failed bool, cluster string)
}{
	{"postgresql.cnpg.io", "Backup", func(o map[string]any) (string, bool, bool, string) {
		ph := str(o, "status", "phase")
		return ph, ph == "completed", ph == "failed", str(o, "spec", "cluster", "name")
	}},
	{"psmdb.percona.com", "PerconaServerMongoDBBackup", func(o map[string]any) (string, bool, bool, string) {
		st := str(o, "status", "state")
		return st, st == "ready", st == "error", str(o, "spec", "clusterName")
	}},
	{"pxc.percona.com", "PerconaXtraDBClusterBackup", func(o map[string]any) (string, bool, bool, string) {
		st := str(o, "status", "state")
		return st, st == "Succeeded", st == "Failed", str(o, "spec", "pxcCluster")
	}},
	{"ps.percona.com", "PerconaServerMySQLBackup", func(o map[string]any) (string, bool, bool, string) {
		st := str(o, "status", "state")
		return st, st == "Succeeded", st == "Error" || st == "Failed", str(o, "spec", "clusterName")
	}},
	{"k8s.mariadb.com", "Backup", func(o map[string]any) (string, bool, bool, string) {
		st, reason, _, _ := kube.Condition(o, "Complete")
		return reason, st == "True", reason == "Failed" || reason == "Error", str(o, "spec", "mariaDbRef", "name")
	}},
	{"mysql.oracle.com", "MySQLBackup", func(o map[string]any) (string, bool, bool, string) {
		st := str(o, "status", "status")
		return st, st == "Completed", st == "Error" || st == "Failed", str(o, "spec", "clusterName")
	}},
}

// installedDatabases reports whether any known database operator is there.
func installedDatabases(cat *kube.Catalog) bool {
	for _, k := range dbKinds {
		if _, ok := findKind(cat, k.group, k.kind); ok {
			return true
		}
	}
	return false
}

func loadDatabases(ctx context.Context, env dashEnv) ([]dashSection, error) {
	clusters := dashSection{title: "Databases · engine, state, ready members, version"}
	n, bad := 0, 0
	for _, k := range dbKinds {
		r, ok := findKind(env.catalog, k.group, k.kind)
		if !ok {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		sort.Slice(items, func(i, j int) bool { return nsName(items[i]) < nsName(items[j]) })
		for _, it := range items {
			s := k.eval(it.Object)
			n++
			if !s.healthy {
				bad++
			}
			act := openObject(r, it.GetNamespace(), it.GetName())
			note := styleDim.Render(trunc(strings.TrimSpace(s.note), 60))
			if !s.healthy {
				note = styleErr.Render(trunc(strings.TrimSpace(s.note), 60))
			}
			line := dashLine{
				text: fmt.Sprintf("%s %-22s %-40s %-26s %-6s %-18s %s", okBad(s.healthy, map[bool]string{true: "✓", false: "✗"}[s.healthy]),
					k.engine, trunc(nsName(it), 40), okBad(s.healthy, fmt.Sprintf("%-26s", trunc(orDash(s.state), 26))), s.replicas,
					trunc(s.version, 18), note),
				act: act,
			}
			if op := dbOperatorOf(r); op != nil {
				ns, name := it.GetNamespace(), it.GetName()
				line.keys = []lineKey{{"Q", "client", func(m *Model) tea.Cmd {
					if m.client.ReadOnly {
						return m.setStatus("Database client: "+kube.ErrReadOnly.Error(), true)
					}
					return m.dbClientOf(op, ns, name)
				}}}
			}
			clusters.lines = append(clusters.lines, line)
		}
	}
	if n == 0 && !installedDatabases(env.catalog) {
		return nil, fmt.Errorf("no database operator CRDs found")
	}
	sum := dashSection{title: "Summary", lines: []dashLine{{text: fmt.Sprintf("%d databases   %s", n,
		okBad(bad == 0, fmt.Sprintf("%d not healthy", bad)))}}}

	backups := dashSection{title: "Backups · per database: latest, outcome, failures in the last 7 days"}
	type bagg struct {
		kind, ns, cluster string
		latest            time.Time
		state             string
		ok, failed        bool
		recent, failures  int
		act               func(m *Model) tea.Cmd
	}
	aggs := map[string]*bagg{}
	for _, b := range dbBackupKinds {
		r, ok := findKind(env.catalog, b.group, b.kind)
		if !ok {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		for _, it := range items {
			at := it.GetCreationTimestamp().Time
			state, ok, failed, cluster := b.outcome(it.Object)
			key := b.group + "/" + it.GetNamespace() + "/" + cluster
			g := aggs[key]
			if g == nil {
				g = &bagg{kind: b.kind, ns: it.GetNamespace(), cluster: cluster}
				aggs[key] = g
			}
			if time.Since(at) < 7*24*time.Hour {
				g.recent++
				if failed {
					g.failures++
				}
			}
			if at.After(g.latest) {
				g.latest, g.state, g.ok, g.failed = at, state, ok, failed
				g.act = openObject(r, it.GetNamespace(), it.GetName())
			}
		}
	}
	keys := make([]string, 0, len(aggs))
	for k := range aggs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		g := aggs[k]
		mark := styleWarn.Render("…")
		switch {
		case g.ok:
			mark = styleOK.Render("✓")
		case g.failed:
			mark = styleErr.Render("✗")
		}
		stale := ""
		if time.Since(g.latest) > 48*time.Hour {
			stale = styleWarn.Render("  no backup in 2 days")
		}
		backups.lines = append(backups.lines, dashLine{
			text: fmt.Sprintf("%s %-40s %-14s latest %5s ago %-12s %3d in 7d  %s%s", mark, trunc(g.ns+"/"+orDash(g.cluster), 40), trunc(g.kind, 14),
				age(g.latest), trunc(orDash(g.state), 12), g.recent, okBad(g.failures == 0, fmt.Sprintf("%d failed", g.failures)), stale),
			act: g.act,
		})
	}

	// Operator-managed objects (users, grants, databases…) that are not ready.
	notReady := dashSection{title: "Database objects not ready (users, grants, databases…)"}
	for _, r := range resourcesOfGroup(env.catalog, "k8s.mariadb.com") {
		if r.Kind == "MariaDB" || r.Kind == "Backup" {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		for _, it := range items {
			st, reason, msg, found := kube.Condition(it.Object, "Ready")
			if !found || st == "True" {
				continue
			}
			notReady.lines = append(notReady.lines, dashLine{
				text: fmt.Sprintf("%s %-12s %-45s %s", styleErr.Render("✗"), r.Kind, trunc(nsName(it), 45), styleErr.Render(trunc(reason+": "+msg, 90))),
				act:  openObject(r, it.GetNamespace(), it.GetName()),
			})
		}
	}
	return []dashSection{sum, clusters, notReady, backups}, nil
}

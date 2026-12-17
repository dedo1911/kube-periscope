package ui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// The database client (Q) opens the engine's own client (psql, mysql,
// redis-cli...) in a terminal tab: in the database's container, or in a
// helper pod when that container has none. See kube.DBEngine.

// dbOperator finds the database pods of an operator's object.
type dbOperator struct {
	group, kind string
	selector    string // the pods of the object; %s is its name
	primary     string // the label of the primary, added to the selector; "": none
	container   string // "": the first container whose image is a database
	engine      string // used when the image is not recognized
}

var dbOperators = []dbOperator{
	{"postgresql.cnpg.io", "Cluster", "cnpg.io/cluster=%s,cnpg.io/podRole=instance", "cnpg.io/instanceRole=primary", "postgres", "PostgreSQL"},
	{"acid.zalan.do", "postgresql", "application=spilo,cluster-name=%s", "spilo-role=master", "postgres", "PostgreSQL"},
	{"postgres-operator.crunchydata.com", "PostgresCluster", "postgres-operator.crunchydata.com/cluster=%s,postgres-operator.crunchydata.com/instance-set",
		"postgres-operator.crunchydata.com/role=master", "database", "PostgreSQL"},
	{"pxc.percona.com", "PerconaXtraDBCluster", "app.kubernetes.io/instance=%s,app.kubernetes.io/component=pxc", "", "pxc", "MySQL"},
	{"ps.percona.com", "PerconaServerMySQL", "app.kubernetes.io/instance=%s,app.kubernetes.io/component=database", "mysql.percona.com/primary=true", "mysql", "MySQL"},
	{"psmdb.percona.com", "PerconaServerMongoDB", "app.kubernetes.io/instance=%s,app.kubernetes.io/component=mongod", "", "mongod", "MongoDB"},
	{"k8s.mariadb.com", "MariaDB", "app.kubernetes.io/name=mariadb,app.kubernetes.io/instance=%s", "k8s.mariadb.com/role=primary", "mariadb", "MariaDB"},
	{"mysql.oracle.com", "InnoDBCluster", "mysql.oracle.com/cluster=%s,component=mysqld", "mysql.oracle.com/cluster-role=PRIMARY", "mysql", "MySQL"},
	{"mongodbcommunity.mongodb.com", "MongoDBCommunity", "app=%s-svc", "", "mongod", "MongoDB"},
	{"dragonflydb.io", "Dragonfly", "app=%s", "role=master", "dragonfly", "Redis"},
	{"redis.redis.opstreelabs.in", "Redis", "app=%s", "", "", "Redis"},
	{"redis.redis.opstreelabs.in", "RedisReplication", "app=%s", "redis-role=master", "", "Redis"},
	{"rabbitmq.com", "RabbitmqCluster", "app.kubernetes.io/name=%s,app.kubernetes.io/component=rabbitmq", "", "rabbitmq", "RabbitMQ"},
	{"clickhouse.altinity.com", "ClickHouseInstallation", "clickhouse.altinity.com/chi=%s", "", "", "ClickHouse"},
	{"cassandra.datastax.com", "CassandraDatacenter", "cassandra.datastax.com/datacenter=%s", "", "cassandra", "Cassandra"},
}

func dbOperatorOf(r kube.Resource) *dbOperator {
	for i, op := range dbOperators {
		if op.group == r.Group && op.kind == r.Kind {
			return &dbOperators[i]
		}
	}
	return nil
}

func dbEngineNamed(name string) *kube.DBEngine {
	for _, e := range kube.DBEngines {
		if e.Name == name {
			return e
		}
	}
	return nil
}

// dbClient opens the client of the database behind a row: a pod, a
// workload, a service or a database operator's object.
func (m *Model) dbClient(r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil {
		return nil
	}
	if m.client.ReadOnly {
		return m.setStatus("Database client: "+kube.ErrReadOnly.Error(), true)
	}
	if op := dbOperatorOf(r); op != nil {
		return m.dbClientOf(op, row.Namespace, row.Name)
	}
	return m.withPod(r, row, func(m *Model, pod string, _ []kube.Container) tea.Cmd {
		return m.dbClientIn(row.Namespace, pod, "", nil)
	})
}

// dbClientOf opens the client of an operator's database: on its primary,
// when the operator marks it.
func (m *Model) dbClientOf(op *dbOperator, ns, name string) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		sel := fmt.Sprintf(op.selector, name)
		var pods []string
		var err error
		if op.primary != "" {
			pods, err = c.RunningPods(ctx, ns, sel+","+op.primary)
		}
		if err == nil && len(pods) == 0 {
			pods, err = c.RunningPods(ctx, ns, sel)
		}
		switch {
		case err != nil:
			return statusMsg{err.Error(), true}
		case len(pods) == 0:
			return statusMsg{"no running pods for " + strings.ToLower(op.kind) + " " + name, true}
		}
		engine := dbEngineNamed(op.engine)
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			if len(pods) == 1 {
				return m.dbClientIn(ns, pods[0], op.container, engine)
			}
			m.overlay = newPicker("Pod", pods, pods[0], false, func(m *Model, pod string) tea.Cmd {
				return m.dbClientIn(ns, pod, op.container, engine)
			})
			return nil
		}}
	}
}

// dbClientIn opens the client in a container of a pod; container "" is the
// first whose image is a known database. engine is used when the image is not
// recognized; nil asks.
func (m *Model) dbClientIn(ns, pod, container string, engine *kube.DBEngine) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		ip, cs, err := c.DBContainers(ctx, ns, pod)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		var target *kube.DBContainer
		for i, ct := range cs {
			if container != "" && ct.Name == container || container == "" && ct.Engine != nil {
				target = &cs[i]
				break
			}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			switch {
			case target == nil && container != "":
				return m.setStatus("pod "+pod+" has no container "+container, true)
			case target == nil && len(cs) > 1:
				var names []string
				for _, ct := range cs {
					names = append(names, ct.Name)
				}
				m.overlay = newPicker("No known database image in "+pod+": container", names, names[0], false, func(m *Model, v string) tea.Cmd {
					return m.dbClientIn(ns, pod, v, engine)
				})
				return nil
			case target == nil:
				target = &cs[0]
			}
			e := target.Engine
			if e == nil {
				e = engine
			}
			if e == nil {
				var names []string
				for _, e := range kube.DBEngines {
					names = append(names, e.Name)
				}
				m.overlay = newPicker("Database of "+pod+"/"+target.Name+" ("+target.Image+")", names, "", false, func(m *Model, v string) tea.Cmd {
					return m.dbProbe(ns, pod, ip, target.Name, dbEngineNamed(v))
				})
				return nil
			}
			return m.dbProbe(ns, pod, ip, target.Name, e)
		}}
	}
}

// dbProbe opens the client in the container when it has it, else offers a
// helper pod.
func (m *Model) dbProbe(ns, pod, ip, container string, e *kube.DBEngine) tea.Cmd {
	c := m.client
	place := kube.FilePlace{Namespace: ns, Pod: pod, Container: container}
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		ok, err := c.HasDBClient(ctx, place, e)
		if err != nil && !errors.Is(err, kube.ErrNoShell) {
			return statusMsg{"database client: " + err.Error(), true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			if ok {
				m.addTab(m.newDBTab(ns, pod, container, e, "", nil, e.Name+" · "+pod+" · "+container))
				return nil
			}
			why := pod + "/" + container + " has no " + e.Client()
			if err != nil {
				why = pod + "/" + container + " has no shell"
			}
			return m.askDBHelper(ns, pod, ip, container, e, why)
		}}
	}
}

func (m *Model) newDBTab(ns, pod, container string, e *kube.DBEngine, host string, onClose func(), box string) *termTab {
	t := newTermTabWith(m, ns, pod, container, e.Command(host), e.Client()+" "+pod, onClose)
	t.box = box
	return t
}

// askDBHelper offers a pod with the engine's client that connects to the
// database pod's address with the environment of its container.
func (m *Model) askDBHelper(ns, pod, ip, container string, e *kube.DBEngine, why string) tea.Cmd {
	switch {
	case e.HelperImage() == "":
		return m.setStatus(why+": "+e.Client()+" only works in the database's container", true)
	case ip == "":
		return m.setStatus(why+", and the pod has no address yet for a helper pod", true)
	}
	msg := fmt.Sprintf("%s.\nStart a helper pod (%s) in namespace %s that connects to %s at %s?\n"+
		"It gets the environment of %s, credentials included, and is deleted when the tab is closed.",
		why, e.HelperImage(), ns, pod, ip, container)
	m.overlay = newConfirm(msg, "Start", func(m *Model) tea.Cmd {
		c := m.client
		return tea.Batch(m.setStatus("starting a pod with "+e.Client()+"…", false), func() tea.Msg {
			ctx, cancel := contextTimeout(3 * time.Minute)
			defer cancel()
			helper, err := c.CreateDBClientPod(ctx, ns, pod, container, e)
			if err != nil {
				return statusMsg{"database client: " + err.Error(), true}
			}
			cleanup := func() {
				ctx, cancel := contextTimeout(15 * time.Second)
				defer cancel()
				_ = c.DeletePodNow(ctx, ns, helper)
			}
			release := trackStarting(cleanup)
			if err := c.WaitContainerRunning(ctx, ns, helper, "client", 2*time.Minute); err != nil {
				release()
				cleanups.Go(cleanup)
				return statusMsg{"database client: " + err.Error(), true}
			}
			return cmdMsg{fn: func(m *Model) tea.Cmd {
				release()
				if m.client != c {
					cleanups.Go(cleanup)
					return nil
				}
				m.addTab(m.newDBTab(ns, helper, "client", e, ip, cleanup, e.Name+" · "+pod+" · through "+helper))
				return nil
			}}
		})
	})
	return nil
}

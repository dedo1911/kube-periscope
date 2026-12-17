package kube

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
)

// A database client is the engine's own command-line client (psql, mysql,
// redis-cli...) run in a terminal: in the database's container, or in a
// helper pod when that container has no client. The credentials never pass
// through Periscope or the exec request, whose command the API server's audit
// log may record: the scripts read them from the container's environment and
// files, by name. A helper pod gets the environment of the database's
// container, secret references included.

// DBEngine is a database whose client Periscope can open.
type DBEngine struct {
	Name    string
	match   []string // the image repository contains one of these
	clients []string // the script needs one of these: a name on the PATH or a path
	image   string   // the helper pod's image, with the client; "": no helper pod
	script  string   // runs with $c: the client found, $h: the host, "" for this container
}

// HelperImage is the image of the helper pod, "" when there is none.
func (e *DBEngine) HelperImage() string { return e.image }

// Client is the first client the engine looks for, for messages.
func (e *DBEngine) Client() string { return e.clients[0] }

// notDB marks images that only go with a database: exporters, operators,
// proxies, sidecars, web consoles.
var notDB = []string{"exporter", "operator", "sentinel", "pgbouncer", "router", "proxy", "backup", "agent", "keeper", "manager",
	"medusa", "reaper", "express", "commander", "insight"}

// DBEngines are matched in this order: percona-server-mongodb is MongoDB,
// not MySQL.
var DBEngines = []*DBEngine{
	{Name: "MongoDB", match: []string{"mongo"}, clients: []string{"mongosh", "mongo"}, image: "mongo:8.0", script: `
u= p=$(v MONGO_INITDB_ROOT_PASSWORD)
[ -n "$p" ] && u=$(v MONGO_INITDB_ROOT_USERNAME)
if [ -z "$p" ]; then p=$(v MONGODB_ROOT_PASSWORD); [ -n "$p" ] && u=${MONGODB_ROOT_USER:-root}; fi
# Percona Server for MongoDB: the users secret is in the environment
if [ -z "$p" ] && [ -n "${MONGODB_DATABASE_ADMIN_PASSWORD:-}" ]; then u=$MONGODB_DATABASE_ADMIN_USER p=$MONGODB_DATABASE_ADMIN_PASSWORD; fi
if [ -z "$p" ] && [ -n "${MONGODB_USER_ADMIN_PASSWORD:-}" ]; then u=$MONGODB_USER_ADMIN_USER p=$MONGODB_USER_ADMIN_PASSWORD; fi
[ -n "$h" ] && set -- --host "$h"
# mongosh takes the password only as an argument: it stays in this container
[ -n "$p" ] && set -- "$@" --username="$u" --password="$p" --authenticationDatabase=admin
exec "$c" "$@"`},
	{Name: "YugabyteDB", match: []string{"yugabyte"}, clients: []string{"ysqlsh", "/home/yugabyte/bin/ysqlsh"}, image: "yugabytedb/yugabyte", script: `
# the server listens on the pod's address, not on localhost
exec "$c" -h "${h:-$(hostname)}" -U yugabyte`},
	{Name: "PostgreSQL", match: []string{"postgres", "timescale", "pgvector", "postgis", "spilo"}, clients: []string{"psql"}, image: "postgres:17-alpine", script: `
# CloudNativePG, Crunchy PGO, StackGres: no password, the socket trusts the
# postgres user; official image, Bitnami, Zalando: from the environment.
u=postgres p=$(v POSTGRESQL_POSTGRES_PASSWORD)
if [ -z "$p" ]; then p=$(v POSTGRESQL_PASSWORD); [ -n "$p" ] && u=${POSTGRESQL_USERNAME:-postgres}; fi
if [ -z "$p" ]; then p=$(v POSTGRES_PASSWORD); [ -n "$p" ] && u=${POSTGRES_USER:-postgres}; fi
if [ -z "$p" ] && [ -n "${PGPASSWORD_SUPERUSER:-}" ]; then u=${PGUSER_SUPERUSER:-postgres} p=$PGPASSWORD_SUPERUSER; fi
[ -n "$p" ] && export PGPASSWORD="$p"
[ -n "$h" ] && export PGHOST="$h"
d=${POSTGRESQL_DATABASE:-${POSTGRES_DB:-}}
[ -n "$d" ] && set -- -d "$d"
exec "$c" -U "$u" "$@"`},
	{Name: "MariaDB", match: []string{"mariadb"}, clients: []string{"mariadb", "mysql"}, image: "mariadb:11", script: mysqlScript},
	{Name: "MySQL", match: []string{"mysql", "percona-server", "percona-xtradb"}, clients: []string{"mysql", "mariadb"}, image: "mysql:8.4", script: mysqlScript},
	{Name: "Redis", match: []string{"redis", "valkey", "keydb", "dragonfly"}, clients: []string{"valkey-cli", "redis-cli", "keydb-cli"}, image: "valkey/valkey:8-alpine", script: `
p=
for n in REDISCLI_AUTH VALKEYCLI_AUTH REDIS_PASSWORD VALKEY_PASSWORD KEYDB_PASSWORD DFLY_requirepass DFLY_REQUIREPASS; do
	p=$(v $n)
	[ -n "$p" ] && break
done
[ -n "$p" ] && export REDISCLI_AUTH="$p" VALKEYCLI_AUTH="$p"
[ -n "$h" ] && set -- -h "$h"
# a service named redis sets REDIS_PORT=tcp://...: only a number is a port
case ${REDIS_PORT:-} in '' | *[!0-9]*) ;; *) set -- "$@" -p "$REDIS_PORT" ;; esac
exec "$c" "$@"`},
	{Name: "RabbitMQ", match: []string{"rabbitmq"}, clients: []string{"rabbitmqctl"}, script: `
cat <<'EOF'
RabbitMQ: rabbitmqctl, rabbitmq-diagnostics and rabbitmq-plugins work here without a password.
  rabbitmqctl list_queues name messages consumers
  rabbitmqctl list_exchanges | list_bindings | list_connections | list_users | list_vhosts
  rabbitmq-diagnostics status | cluster_status | alarms | check_running

EOF
for s in bash ash; do command -v $s >/dev/null 2>&1 && exec $s; done
exec sh`},
	{Name: "ClickHouse", match: []string{"clickhouse"}, clients: []string{"clickhouse-client"}, image: "clickhouse/clickhouse-server", script: `
u=${CLICKHOUSE_USER:-${CLICKHOUSE_ADMIN_USER:-}}
p=$(v CLICKHOUSE_PASSWORD)
[ -z "$p" ] && p=$(v CLICKHOUSE_ADMIN_PASSWORD)
[ -n "$h" ] && set -- --host "$h"
[ -n "$u" ] && set -- "$@" --user="$u"
[ -n "$p" ] && export CLICKHOUSE_PASSWORD="$p"
exec "$c" "$@"`},
	{Name: "Cassandra", match: []string{"cassandra", "cass-management-api", "scylla"}, clients: []string{"cqlsh"}, image: "cassandra:5", script: `
u=${CASSANDRA_USER:-${SCYLLADB_USER:-cassandra}}
p=$(v CASSANDRA_PASSWORD)
[ -z "$p" ] && p=$(v SCYLLADB_PASSWORD)
f=
if [ -n "$p" ]; then
	set -- --username="$u"
	# cqlsh takes the password from a file or as an argument, which other
	# processes can see: from a file, unless its format would change it.
	# cqlsh 4.1 has a credentials file, older ones only cqlshrc.
	o=
	case $p in
	*[[:space:]]*) ;;
	*)
		case $("$c" --help 2>/dev/null) in
		*--credentials*) o=--credentials s=plain_text_auth ;;
		*--cqlshrc*) [ -e ~/.cassandra/cqlshrc ] || [ -e ~/.cqlshrc ] || { o=--cqlshrc s=authentication; } ;;
		esac
		;;
	esac
	if [ -n "$o" ] && f=$(mktemp 2>/dev/null) && printf '[%s]\npassword = %s\n' "$s" "$p" > "$f"; then
		set -- "$@" "$o=$f"
	else
		[ -n "$f" ] && rm -f -- "$f"
		f=
		set -- "$@" --password="$p"
	fi
fi
[ -n "$h" ] && set -- "$@" "$h"
[ -n "$f" ] || exec "$c" "$@"
# not exec: the file is deleted when cqlsh ends
trap 'rm -f -- "$f"' EXIT
trap 'exit 1' HUP TERM
trap : INT
"$c" "$@"`},
	{Name: "SQL Server", match: []string{"mssql", "azure-sql-edge"}, clients: []string{"sqlcmd", "/opt/mssql-tools18/bin/sqlcmd", "/opt/mssql-tools/bin/sqlcmd"},
		image: "mcr.microsoft.com/mssql/server:2022-latest", script: `
p=$(v MSSQL_SA_PASSWORD)
[ -z "$p" ] && p=$(v SA_PASSWORD)
[ -n "$p" ] && export SQLCMDPASSWORD="$p"
# -C: the server's certificate is self-signed
exec "$c" -C -S "${h:-localhost}" -U sa`},
	{Name: "CockroachDB", match: []string{"cockroach"}, clients: []string{"cockroach"}, image: "cockroachdb/cockroach", script: `
if [ -r /cockroach/cockroach-certs/ca.crt ]; then set -- --certs-dir=/cockroach/cockroach-certs; else set -- --insecure; fi
exec "$c" sql --host="${h:-localhost}" "$@"`},
	{Name: "Neo4j", match: []string{"neo4j"}, clients: []string{"cypher-shell"}, image: "neo4j:5", script: `
a=${NEO4J_AUTH:-}
[ -z "$a" ] && [ -n "${NEO4J_AUTH_PATH:-}" ] && [ -r "$NEO4J_AUTH_PATH" ] && a=$(cat "$NEO4J_AUTH_PATH")
case $a in */*) export NEO4J_USERNAME="${a%%/*}" NEO4J_PASSWORD="${a#*/}" ;; esac
[ -z "${NEO4J_USERNAME:-}" ] && [ -n "${NEO4J_PASSWORD:-}" ] && export NEO4J_USERNAME=neo4j
[ -n "$h" ] && export NEO4J_ADDRESS="neo4j://$h:7687"
exec "$c"`},
}

const mysqlScript = `
p=
for n in MARIADB_ROOT_PASSWORD MYSQL_ROOT_PASSWORD; do
	p=$(v $n)
	[ -n "$p" ] && break
done
# Percona Server for MySQL: one file per user
[ -z "$p" ] && [ -r /etc/mysql/mysql-users-secret/root ] && p=$(cat /etc/mysql/mysql-users-secret/root)
u=${MARIADB_ROOT_USER:-${MYSQL_ROOT_USER:-root}}
[ -n "$h" ] && set -- -h "$h"
d=${MARIADB_DATABASE:-${MYSQL_DATABASE:-}}
[ -n "$d" ] && set -- "$@" "$d"
if [ -n "$p" ]; then
	export MYSQL_PWD="$p"
	exec "$c" -u "$u" "$@"
fi
# Oracle MySQL Operator: a local account on the socket, for the user mysql
[ -z "$h" ] && "$c" -u localroot -e 'select 1' >/dev/null 2>&1 && exec "$c" -u localroot "$@"
exec "$c" -u "$u" -p "$@"`

// dbPrelude finds the client ($c) and reads the host ($h, the first argument).
// v NAME prints $NAME, or the content of the file $NAME_FILE names.
const dbPrelude = `h=$1
set --
v() {
	eval "x=\${$1:-}"
	if [ -z "$x" ]; then
		eval "f=\${$1_FILE:-}"
		[ -n "$f" ] && [ -r "$f" ] && x=$(cat "$f")
	fi
	printf '%s' "$x"
}
c=
for n in CLIENTS; do c=$(command -v "$n" 2>/dev/null) && break; done
`

func (e *DBEngine) prelude() string {
	return strings.Replace(dbPrelude, "CLIENTS", strings.Join(e.clients, " "), 1)
}

// Command is the exec command that opens the client; host is "" in the
// database's own container.
func (e *DBEngine) Command(host string) []string {
	script := e.prelude() + `[ -n "$c" ] || { echo "kscope: no ` + e.clients[0] + ` in this container" >&2; exit 127; }` + e.script
	return []string{"sh", "-c", script, "sh", host}
}

// DBEngineFor finds the engine of a container image; nil when it is not a
// known database.
func DBEngineFor(image string) *DBEngine {
	repo := strings.ToLower(image)
	if i := strings.IndexByte(repo, '@'); i >= 0 {
		repo = repo[:i]
	}
	if i := strings.LastIndexByte(repo, ':'); i > strings.LastIndexByte(repo, '/') {
		repo = repo[:i]
	}
	// only the image's own name: registry paths such as dockerhub-proxy are not
	name := path.Base(repo)
	for _, n := range notDB {
		if strings.Contains(name, n) {
			return nil
		}
	}
	for _, e := range DBEngines {
		for _, m := range e.match {
			if strings.Contains(repo, m) {
				return e
			}
		}
	}
	return nil
}

// DBContainer is a container of a pod and the database its image runs.
type DBContainer struct {
	Name, Image string
	Engine      *DBEngine // nil: not a known database
}

// DBContainers lists the containers of a pod with their database engines,
// and the pod's address.
func (c *Client) DBContainers(ctx context.Context, ns, pod string) (ip string, cs []DBContainer, err error) {
	p, err := c.Core.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return "", nil, err
	}
	for _, ct := range p.Spec.Containers {
		cs = append(cs, DBContainer{Name: ct.Name, Image: ct.Image, Engine: DBEngineFor(ct.Image)})
	}
	return p.Status.PodIP, cs, nil
}

// HasDBClient reports whether a container has the engine's client; without a
// shell it returns ErrNoShell.
func (c *Client) HasDBClient(ctx context.Context, p FilePlace, e *DBEngine) (bool, error) {
	var out bytes.Buffer
	if err := c.script(ctx, p, nil, &out, e.prelude()+`printf '%s' "$c"`, ""); err != nil {
		return false, err
	}
	return out.Len() > 0, nil
}

// CreateDBClientPod starts a pod with the engine's client and the environment
// of the database's container (its credentials). Delete it when done.
func (c *Client) CreateDBClientPod(ctx context.Context, ns, pod, container string, e *DBEngine) (string, error) {
	if err := c.checkWrite(); err != nil {
		return "", err
	}
	if e.image == "" {
		return "", fmt.Errorf("%s has no client that can run in another pod", e.Name)
	}
	src, err := c.Core.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	var env []corev1.EnvVar
	var envFrom []corev1.EnvFromSource
	for _, ct := range src.Spec.Containers {
		if ct.Name != container {
			continue
		}
		envFrom = ct.EnvFrom
		for _, v := range ct.Env {
			// fields of the pod and resources of containers would be this pod's, or invalid here
			if v.ValueFrom == nil || v.ValueFrom.SecretKeyRef != nil || v.ValueFrom.ConfigMapKeyRef != nil {
				env = append(env, v)
			}
		}
	}
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kscope-db-" + rand.String(6), Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kscope", "kscope/db-client": "true"},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: ptr(int64(0)),
			ActiveDeadlineSeconds:         helperDeadline(),
			AutomountServiceAccountToken:  ptr(false),
			Containers: []corev1.Container{{
				Name: "client", Image: e.image, Command: keepAlive,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Env:             env, EnvFrom: envFrom,
				SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptr(false)},
			}},
		},
	}
	if _, err := c.Core.CoreV1().Pods(ns).Create(ctx, p, metav1.CreateOptions{FieldManager: "kscope"}); err != nil {
		return "", err
	}
	return p.Name, nil
}

// RunningPods lists the running pods that match a label selector, by name.
func (c *Client) RunningPods(ctx context.Context, ns, selector string) ([]string, error) {
	l, err := c.Core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range l.Items {
		if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil {
			out = append(out, p.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

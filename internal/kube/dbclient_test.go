package kube

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDBEngineFor(t *testing.T) {
	for image, want := range map[string]string{
		"postgres:17": "PostgreSQL",
		"ghcr.io/cloudnative-pg/postgresql:16.4@sha256:abc":            "PostgreSQL",
		"ghcr.io/zalando/spilo-16:3.3-p1":                              "PostgreSQL",
		"timescale/timescaledb-ha:pg16":                                "PostgreSQL",
		"docker.io/bitnami/postgresql:16":                              "PostgreSQL",
		"mysql:8.4":                                                    "MySQL",
		"container-registry.oracle.com/mysql/community-server:9.1":     "MySQL",
		"percona/percona-xtradb-cluster:8.0":                           "MySQL",
		"percona/percona-server:8.4":                                   "MySQL",
		"mariadb:11.4":                                                 "MariaDB",
		"percona/percona-server-mongodb:7.0":                           "MongoDB",
		"mongo:8":                                                      "MongoDB",
		"redis:7-alpine":                                               "Redis",
		"valkey/valkey:8":                                              "Redis",
		"docker.dragonflydb.io/dragonflydb/dragonfly:v1":               "Redis",
		"rabbitmq:4-management":                                        "RabbitMQ",
		"clickhouse/clickhouse-server:24":                              "ClickHouse",
		"k8ssandra/cass-management-api:4.1":                            "Cassandra",
		"mcr.microsoft.com/mssql/server:2022-latest":                   "SQL Server",
		"cockroachdb/cockroach:v24":                                    "CockroachDB",
		"neo4j:5":                                                      "Neo4j",
		"yugabytedb/yugabyte:2.20":                                     "YugabyteDB",
		"localhost:5000/postgres":                                      "PostgreSQL",
		"quay.io/prometheuscommunity/postgres-exporter":                "",
		"bitnami/redis-sentinel:7":                                     "",
		"mongo-express:1":                                              "",
		"ghcr.io/cloudnative-pg/cloudnative-pg:1.24":                   "",
		"nginx:1.27":                                                   "",
		"localhost:5000/web":                                           "",
		"gitlab.example.com/g/dependency_proxy/containers/postgres:17": "PostgreSQL",
		"harbor.example.com/dockerhub-proxy/library/mysql:8.4":         "MySQL",
		"nexus.example.com/docker-proxy/library/redis:7":               "Redis",
		"harbor.example.com/dockerhub-proxy/bitnami/redis-exporter":    "",
	} {
		got := ""
		if e := DBEngineFor(image); e != nil {
			got = e.Name
		}
		if got != want {
			t.Errorf("%s: %q, want %q", image, got, want)
		}
	}
}

func engine(name string) *DBEngine {
	for _, e := range DBEngines {
		if e.Name == name {
			return e
		}
	}
	panic(name)
}

// fakeClients makes a directory of clients that print their arguments and
// the variables that carry credentials.
func fakeClients(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		script := `#!/bin/sh
printf '%s' "$(basename "$0")"
for a; do printf ' [%s]' "$a"; done
for v in PGPASSWORD PGHOST MYSQL_PWD REDISCLI_AUTH VALKEYCLI_AUTH SQLCMDPASSWORD NEO4J_USERNAME NEO4J_PASSWORD NEO4J_ADDRESS CLICKHOUSE_PASSWORD; do
	eval "x=\${$v:-}"
	[ -n "$x" ] && printf ' %s=%s' "$v" "$x"
done
echo
`
		if err := os.WriteFile(filepath.Join(dir, n), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runClient(t *testing.T, e *DBEngine, bin, host string, env ...string) (string, error) {
	t.Helper()
	cmd := e.Command(host)
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin"}, env...)
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestDBClientScripts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	bin := fakeClients(t, "psql", "mysql", "mariadb", "valkey-cli", "mongosh", "clickhouse-client", "cqlsh", "sqlcmd", "cockroach", "cypher-shell", "ysqlsh")
	secret := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(secret, []byte("from-file"), 0o600)
	for _, tc := range []struct {
		engine, host string
		env          []string
		want         string
	}{
		// CloudNativePG: no credentials, peer authentication
		{"PostgreSQL", "", nil, "psql [-U] [postgres]"},
		{"PostgreSQL", "", []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=s3cr$t 'x'", "POSTGRES_DB=appdb"},
			"psql [-U] [app] [-d] [appdb] PGPASSWORD=s3cr$t 'x'"},
		{"PostgreSQL", "", []string{"POSTGRESQL_USERNAME=app", "POSTGRESQL_PASSWORD=user", "POSTGRESQL_POSTGRES_PASSWORD=admin"},
			"psql [-U] [postgres] PGPASSWORD=admin"},
		{"PostgreSQL", "", []string{"POSTGRES_PASSWORD_FILE=" + secret}, "psql [-U] [postgres] PGPASSWORD=from-file"},
		{"PostgreSQL", "10.0.0.5", []string{"PGUSER_SUPERUSER=postgres", "PGPASSWORD_SUPERUSER=z"},
			"psql [-U] [postgres] PGPASSWORD=z PGHOST=10.0.0.5"},
		{"MariaDB", "", []string{"MARIADB_ROOT_PASSWORD=r", "MARIADB_DATABASE=shop"}, "mariadb [-u] [root] [shop] MYSQL_PWD=r"},
		{"MySQL", "10.0.0.6", []string{"MYSQL_ROOT_PASSWORD=r"}, "mysql [-u] [root] [-h] [10.0.0.6] MYSQL_PWD=r"},
		// no password known: the client asks for it
		{"MySQL", "10.0.0.6", nil, "mysql [-u] [root] [-p] [-h] [10.0.0.6]"},
		{"Redis", "", []string{"REDIS_PASSWORD=p", "REDIS_PORT=tcp://10.1.2.3:6379"}, "valkey-cli REDISCLI_AUTH=p VALKEYCLI_AUTH=p"},
		{"Redis", "10.0.0.7", []string{"DFLY_requirepass=d", "REDIS_PORT=6380"}, "valkey-cli [-h] [10.0.0.7] [-p] [6380] REDISCLI_AUTH=d VALKEYCLI_AUTH=d"},
		{"MongoDB", "", []string{"MONGO_INITDB_ROOT_USERNAME=root", "MONGO_INITDB_ROOT_PASSWORD=m"},
			"mongosh [--username=root] [--password=m] [--authenticationDatabase=admin]"},
		{"MongoDB", "", []string{"MONGODB_DATABASE_ADMIN_USER=databaseAdmin", "MONGODB_DATABASE_ADMIN_PASSWORD=pc", "MONGODB_USER_ADMIN_PASSWORD=ua"},
			"mongosh [--username=databaseAdmin] [--password=pc] [--authenticationDatabase=admin]"},
		{"MongoDB", "10.0.0.8", nil, "mongosh [--host] [10.0.0.8]"},
		{"ClickHouse", "", []string{"CLICKHOUSE_USER=u", "CLICKHOUSE_PASSWORD=-c"}, "clickhouse-client [--user=u] CLICKHOUSE_PASSWORD=-c"},
		{"Cassandra", "", []string{"CASSANDRA_PASSWORD=-k"}, "cqlsh [--username=cassandra] [--password=-k]"},
		{"SQL Server", "", []string{"MSSQL_SA_PASSWORD=q"}, "sqlcmd [-C] [-S] [localhost] [-U] [sa] SQLCMDPASSWORD=q"},
		{"CockroachDB", "", nil, "cockroach [sql] [--host=localhost] [--insecure]"},
		{"Neo4j", "", []string{"NEO4J_AUTH=neo4j/pass/word"}, "cypher-shell NEO4J_USERNAME=neo4j NEO4J_PASSWORD=pass/word"},
		{"YugabyteDB", "10.0.0.9", nil, "ysqlsh [-h] [10.0.0.9] [-U] [yugabyte]"},
	} {
		got, err := runClient(t, engine(tc.engine), bin, tc.host, tc.env...)
		if err != nil || got != tc.want {
			t.Errorf("%s %v:\n got %s (%v)\nwant %s", tc.engine, tc.env, got, err, tc.want)
		}
	}
	// the password is never in the command sent to the API server
	for _, e := range DBEngines {
		if cmd := strings.Join(e.Command("h"), " "); strings.Contains(cmd, "s3cr") {
			t.Errorf("%s: %s", e.Name, cmd)
		}
	}
	cmd := engine("PostgreSQL").Command("")
	none := exec.Command(cmd[0], cmd[1:]...)
	none.Env = []string{"PATH=" + t.TempDir()}
	if out, err := none.CombinedOutput(); err == nil || !strings.Contains(string(out), "no psql in this container") {
		t.Errorf("without the client: %q %v", out, err)
	}
}

// The password of cqlsh goes in a file that only its user can read, and that
// is deleted at the end.
func TestCqlshPasswordFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	for _, tc := range []struct{ name, help, password, rc, want string }{
		{"4.1", "--cqlshrc --credentials", "p%w;#=1", "", "--username=cassandra --credentials=F h\n[plain_text_auth]\npassword = p%w;#=1\n"},
		{"4.0", "--cqlshrc", "pw", "", "--username=cassandra --cqlshrc=F h\n[authentication]\npassword = pw\n"},
		{"4.0 with a cqlshrc", "--cqlshrc", "pw", "x", "--username=cassandra --password=pw h\n"},
		{"a space", "--credentials", "p w", "", "--username=cassandra --password=p w h\n"},
	} {
		bin, tmp, home := t.TempDir(), t.TempDir(), t.TempDir()
		script := `#!/bin/sh
[ "$1" = --help ] && { echo "` + tc.help + `"; exit; }
echo "$*" | sed "s,=[^ ]*/[^ ]*,=F,"
for a; do case $a in *=/*) f=${a#*=}; cat "$f"; ls -l "$f" | cut -c1-10 >&2 ;; esac; done
exit 3
`
		os.WriteFile(filepath.Join(bin, "cqlsh"), []byte(script), 0o755)
		if tc.rc != "" {
			os.WriteFile(filepath.Join(home, ".cqlshrc"), []byte(tc.rc), 0o600)
		}
		// mktemp of macOS ignores TMPDIR for this form: one of the test's own
		os.WriteFile(filepath.Join(bin, "mktemp"), []byte("#!/bin/sh\numask 077; f="+tmp+"/pw; : > $f; echo $f\n"), 0o755)
		cmd := engine("Cassandra").Command("h")
		c := exec.Command(cmd[0], cmd[1:]...)
		c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home, "CASSANDRA_PASSWORD=" + tc.password}
		var errOut strings.Builder
		c.Stderr = &errOut
		out, err := c.Output()
		var exit *exec.ExitError
		if string(out) != tc.want || !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Errorf("%s:\n got %q (%v)\nwant %q", tc.name, out, err, tc.want)
		}
		if strings.Contains(tc.want, "=F") && strings.TrimSpace(errOut.String()) != "-rw-------" {
			t.Errorf("%s: mode %q", tc.name, errOut.String())
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("%s: the file with the password was left behind", tc.name)
		}
	}
}

func TestHasDBClient(t *testing.T) {
	c, ctx := localClient(t), context.Background()
	bin := fakeClients(t, "redis-cli")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	os.Symlink(sh, filepath.Join(bin, "sh"))
	t.Setenv("PATH", bin) // not a psql of this machine
	if ok, err := c.HasDBClient(ctx, FilePlace{}, engine("Redis")); !ok || err != nil {
		t.Errorf("redis-cli: %v %v", ok, err)
	}
	if ok, err := c.HasDBClient(ctx, FilePlace{}, engine("PostgreSQL")); ok || err != nil {
		t.Errorf("psql: %v %v", ok, err)
	}
	noShell := &Client{exec: func(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
		return errors.New(`exec: "sh": executable file not found in $PATH`)
	}}
	if _, err := noShell.HasDBClient(ctx, FilePlace{}, engine("Redis")); !errors.Is(err, ErrNoShell) {
		t.Errorf("distroless: %v", err)
	}
}

func TestCreateDBClientPod(t *testing.T) {
	db := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "x"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "exporter", Env: []corev1.EnvVar{{Name: "NOT_THIS", Value: "x"}}},
			{Name: "db", Image: "dragonfly", EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "all"}}}},
				Env: []corev1.EnvVar{
					{Name: "PLAIN", Value: "1"},
					{Name: "DFLY_requirepass", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{Key: "password"}}},
					{Name: "POD_IP", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.podIP"}}},
					{Name: "LIMIT", ValueFrom: &corev1.EnvVarSource{ResourceFieldRef: &corev1.ResourceFieldSelector{ContainerName: "db", Resource: "limits.memory"}}},
				}},
		}},
	}
	cs := fake.NewClientset(db)
	c, ctx := &Client{Core: cs}, context.Background()
	name, err := c.CreateDBClientPod(ctx, "x", "db-0", "db", engine("Redis"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cs.CoreV1().Pods("x").Get(ctx, name, metav1.GetOptions{})
	ct := p.Spec.Containers[0]
	var env []string
	for _, v := range ct.Env {
		env = append(env, v.Name)
	}
	if strings.Join(env, ",") != "PLAIN,DFLY_requirepass" || len(ct.EnvFrom) != 1 || ct.Image != engine("Redis").image ||
		p.Spec.ActiveDeadlineSeconds == nil || *p.Spec.AutomountServiceAccountToken {
		t.Errorf("env %v, %+v", env, p.Spec)
	}
	if _, err := c.CreateDBClientPod(ctx, "x", "db-0", "db", engine("RabbitMQ")); err == nil {
		t.Error("RabbitMQ's client needs the node's cookie: no helper pod")
	}
	if _, err := (&Client{Core: cs, ReadOnly: true}).CreateDBClientPod(ctx, "x", "db-0", "db", engine("Redis")); !errors.Is(err, ErrReadOnly) {
		t.Errorf("read-only: %v", err)
	}
}

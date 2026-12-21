package kube

import (
	"strings"
	"testing"
	"time"
)

// The credentials below are made up. The known shapes are put together here,
// so that secret scanners do not report this file.
func shape(parts ...string) string { return strings.Join(parts, "") }

var fakeJWT = shape("eyJ", "hbGciOiJIUzI1NiJ9", ".eyJzdWIiOiJhbGljZSJ9", ".s0mes1gnature_x-y")

func TestRedactHides(t *testing.T) {
	b64 := strings.Repeat("MIIEvQIBADANBgkqhkiG", 3) + "9w0B"
	pem := "-----BEGIN RSA PRIVATE " + "KEY-----"
	end := "-----END RSA PRIVATE " + "KEY-----"
	for _, c := range []struct {
		name, in string
		gone     []string // what must not be left
		want     string   // "": not checked
		n        int
	}{
		{name: "key=value", in: "connect password=hunter2 user=bob", gone: []string{"hunter2"}, want: "connect password=[REDACTED] user=bob", n: 1},
		{name: "punctuation in it", in: "x password=a,b;c&d)e next", gone: []string{"a,b", "c&d", ")e"}, want: "x password=[REDACTED] next", n: 1},
		{name: "env name", in: "DB_PASSWORD=hunter2 MY_API_KEY=k1 AWS_SECRET_ACCESS_KEY=abc/def+g", gone: []string{"hunter2", "k1", "abc"}, n: 3},
		{name: "more names", in: "dbPass=p1 db_pass=p2 PASSWORD_1=p3 clientSecret=p4 x-api-key: p5 passwd=p6 AccountKey=p7== signing-key=p8", gone: []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8"}, n: 8},
		{name: "colon", in: "login with password:hunter2 and token: abc123", gone: []string{"hunter2", "abc123"}, want: "login with password:[REDACTED] and token: [REDACTED]", n: 2},
		{name: "quoted", in: `password="two words" next='x'`, want: `password="[REDACTED]" next='x'`, n: 1},
		{name: "escaped quote in it", in: `password="a\"b c" next`, want: `password="[REDACTED]" next`, n: 1},
		{name: "quote never closed", in: `password="two wor`, want: `password="[REDACTED]`, n: 1},
		{name: "json", in: `{"user":"bob","password":"hun,t}er2","n":1}`, want: `{"user":"bob","password":"[REDACTED]","n":1}`, n: 1},
		{name: "json with spaces", in: `{"token" : "abc" , "x": 1}`, want: `{"token" : "[REDACTED]" , "x": 1}`, n: 1},
		{name: "json number and list", in: `{"secret":12345,"token":["a1","b2"],"level":"info"}`, gone: []string{"12345", "a1", "b2"}, want: `{"secret":[REDACTED],"token":[REDACTED],"level":"info"}`, n: 2},
		{name: "json in a string", in: `{"msg":"{\"password\":\"hunter2\",\"a\":1}"}`, want: `{"msg":"{\"password\":\"[REDACTED]\",\"a\":1}"}`, n: 1},
		{name: "pair in a json message", in: `{"msg":"bad password=abc","level":"error"}`, want: `{"msg":"bad password=[REDACTED]","level":"error"}`, n: 1},
		{name: "bracket in it", in: "y password=[a]hunter2 x", want: "y password=[REDACTED] x", n: 1},
		{name: "nested", in: `{"credentials":{"user":"bob","password":"hunter2"}}`, want: `{"credentials":{"user":"bob","password":"[REDACTED]"}}`, n: 1},
		{name: "docker config", in: `{"auths":{"r.io":{"auth":"dXNlcjpw"}}}`, gone: []string{"dXNl"}, n: 1},
		{name: "yaml", in: "db:\n  user: bob\n  password: my pass phrase\n  port: 1", want: "db:\n  user: bob\n  password: [REDACTED]\n  port: 1", n: 1},
		{name: "yaml list", in: "- token: abc", want: "- token: [REDACTED]", n: 1},
		{name: "yaml block", in: "password: |\n  line one\n\n  line two\nuser: bob", want: "password: |\n  [REDACTED]\nuser: bob", n: 1},
		{name: "env in yaml", in: "- name: DB_PASSWORD\n  value: hunter2\n- name: X\n  value: y", want: "- name: DB_PASSWORD\n  value: [REDACTED]\n- name: X\n  value: y", n: 1},
		{name: "env in json", in: `{"name":"API_KEY","value":"hunter2"}`, gone: []string{"hunter2"}, n: 1},
		{name: "go map", in: "cfg map[password:hunter2 user:bob]", want: "cfg map[password:[REDACTED] user:bob]", n: 1},
		{name: "go struct", in: "{User:bob Password:hunter2}", want: "{User:bob Password:[REDACTED]}", n: 1},
		{name: "ruby, python", in: `:password=>"p1", {'token': 'p2'}, {'secret': b'p,3'}`, gone: []string{"p1", "p2", "p,3"}, n: 3},
		{name: "query", in: "GET /cb?token=abc123&user=bob HTTP/1.1", want: "GET /cb?token=[REDACTED]&user=bob HTTP/1.1", n: 1},
		{name: "signed url", in: "https://b.s3/x?X-Amz-Signature=deadbeef&X-Amz-Date=1 https://a.blob/x?sv=1&sig=abc%3D", gone: []string{"deadbeef", "abc%3D"}, n: 2},
		{name: "connection string", in: "Server=db;User Id=sa;Password=hunter2;Encrypt=true", want: "Server=db;User Id=sa;Password=[REDACTED];Encrypt=true", n: 1},
		{name: "xml", in: "<user>bob</user><password>hunter2</password>", want: "<user>bob</user><password>[REDACTED]</password>", n: 1},
		{name: "flags", in: `run --password hunter2 --token "a b" --api-key=k1 --verbose`, want: `run --password [REDACTED] --token [REDACTED] --api-key=[REDACTED] --verbose`, n: 3},
		{name: "flags in a list", in: `args ["--db-password","hunter2","--x"]`, gone: []string{"hunter2"}, n: 1},
		{name: "curl", in: "curl -u bob:hunter2 https://x", gone: []string{"hunter2"}, n: 1},
		{name: "sql", in: "CREATE USER bob IDENTIFIED BY 'hunter2'; ALTER ROLE x PASSWORD 'p2'", gone: []string{"hunter2", "p2"}, n: 2},
		{name: "redis", in: "requirepass hunter2", gone: []string{"hunter2"}, n: 1},

		{name: "bearer header", in: "Authorization: Bearer abc.def-123 trailing", want: "Authorization: [REDACTED]", n: 1},
		{name: "basic header", in: `curl -H "Authorization: Basic dXNlcjpwYXNz" https://x`, want: `curl -H "Authorization: [REDACTED]" https://x`, n: 1},
		{name: "digest header", in: `authorization: Digest username="bob", response="6629fae4"`, gone: []string{"6629fae4"}, n: 1},
		{name: "go headers", in: "map[Authorization:[Bearer abc123] Accept:[*/*]]", want: "map[Authorization:[REDACTED] Accept:[*/*]]", n: 1},
		{name: "json header", in: `{"Authorization":"Bearer abc123","Accept":"x"}`, want: `{"Authorization":"[REDACTED]","Accept":"x"}`, n: 1},
		{name: "cookies", in: "Set-Cookie: sid=abc; Path=/", gone: []string{"abc"}, n: 1},
		{name: "bearer alone", in: "sent bearer abcdefgh1234 to x", want: "sent bearer [REDACTED] to x", n: 1},
		{name: "jwt", in: "got " + fakeJWT + " from x", want: "got [REDACTED] from x", n: 1},
		{name: "jwt cut short", in: "got " + fakeJWT[:40], want: "got [REDACTED]", n: 1},
		{name: "jwt of a token, once", in: "token=" + fakeJWT, want: "token=[REDACTED]", n: 1},

		{name: "word after the key", in: "DB_PASSWORD_PROD=p1x POSTGRES_PASSWORD_REPLICA=p2x TOKEN_GITHUB=p3x API_KEY_STRIPE=p4x dbPasswordProd=p5x", gone: []string{"p1x", "p2x", "p3x", "p4x", "p5x"}, n: 5},
		{name: "secret key", in: "secret key: p1x", want: "secret key: [REDACTED]", n: 1},
		{name: "names of more words", in: "got Secret Access Key: p1x and private key: p2x, invalid api key: p3x; API key provided: p4x", gone: []string{"p1x", "p2x", "p3x", "p4x"}, n: 4},
		{name: "plurals", in: "with secrets=p1x tokens: p2x api_keys: p3x", want: "with secrets=[REDACTED] tokens: [REDACTED] api_keys: [REDACTED]", n: 3},
		{name: "object of a secret", in: `{"password":{"value":"p1x"},"user":{"value":"bob"}}`, want: `{"password":{"value":"[REDACTED]"},"user":{"value":"bob"}}`, n: 1},
		{name: "key and value", in: `{"key":"DB_PASSWORD","value":"p1x"}`, want: `{"key":"DB_PASSWORD","value":"[REDACTED]"}`, n: 1},
		{name: "value before its name", in: `{"value":"p1x","name":"DB_PASSWORD"}`, want: `{"value":"[REDACTED]","name":"DB_PASSWORD"}`, n: 1},
		{name: "go variables", in: `{Name:DB_PASSWORD Value:p1x ValueFrom:nil} {Name:"API_TOKEN", Value:"p2x"} {DB_PASSWORD p3x <nil>}`, gone: []string{"p1x", "p2x", "p3x"}, n: 3},
		{name: "value in the next line", in: "password:\n  p1x y\nuser: bob", want: "password:\n  [REDACTED]\nuser: bob", n: 1},
		{name: "list in the next lines", in: "tokens:\n- p1x\n- p2x\nuser: bob", want: "tokens:\n[REDACTED]\nuser: bob", n: 1},
		{name: "laravel", in: "APP_KEY=base64:p1x/y=", gone: []string{"p1x"}, n: 1},
		{name: "password is", in: "The password is p1x, the token was p2x", want: "The password is [REDACTED], the token was [REDACTED]", n: 2},
		{name: "password is, next line", in: "The password is\np1x", want: "The password is\n[REDACTED]", n: 1},
		{name: "spew", in: ` Password:(string) (len=10) "p1x", User:(string) (len=3) "bob"`, want: ` Password:(string) (len=10) "[REDACTED]", User:(string) (len=3) "bob"`, n: 1},
		{name: "password like a port", in: "postgres://app:12345/Zx9@db/app postgres://app:8080?Zx9@db/app", want: "postgres://[REDACTED]@db/app postgres://[REDACTED]@db/app", n: 2},
		{name: "no scheme", in: "dsn app:p1x@db.example.com:5432/app and app:p2x@/dbname", want: "dsn [REDACTED]@db.example.com:5432/app and [REDACTED]@/dbname", n: 2},
		{name: "oracle", in: "jdbc:oracle:thin:app/p1x@db:1521:orcl", want: "jdbc:oracle:thin:[REDACTED]@db:1521:orcl", n: 1},
		{name: "word of an error as value", in: "POSTGRES_PASSWORD=secret", want: "POSTGRES_PASSWORD=[REDACTED]", n: 1},
		{name: "word of an error, yaml", in: "password: secret", want: "password: [REDACTED]", n: 1},
		{name: "words of an error as value", in: "password=open sesame", want: "password=[REDACTED]", n: 1},
		{name: "any word after =", in: "x token=invalid password=true", want: "x token=[REDACTED] password=[REDACTED]", n: 2},
		{name: "token in an error", in: "token: invalid Zx9kQ2vLm7 given", want: "token: invalid [REDACTED] given", n: 1},
		{name: "password, none, then more", in: "password: none Zx9", want: "password: [REDACTED]", n: 1},
		{name: "compared", in: `if password == "p1x" {`, want: `if password == "[REDACTED]" {`, n: 1},
		{name: "mysql client", in: "mysql -uroot -pp1x -h db", want: "mysql -uroot -p[REDACTED] -h db", n: 1},

		{name: "url", in: "dial postgres://bob:hunter2@db:5432/app?sslmode=off", want: "dial postgres://[REDACTED]@db:5432/app?sslmode=off", n: 1},
		{name: "url with odd password", in: "amqp://bob:h/un@ter?2@mq/ x", want: "amqp://[REDACTED]@mq/ x", n: 1},
		{name: "url without a user", in: "redis://:hunter2@cache:6379", want: "redis://[REDACTED]@cache:6379", n: 1},
		{name: "url with digits only", in: "redis://bob:12345@cache", want: "redis://[REDACTED]@cache", n: 1},
		{name: "url with a token", in: "https://0123456789abcdef@sentry.example/1", want: "https://[REDACTED]@sentry.example/1", n: 1},
		{name: "url after another", in: "http://a:80/x,https://bob:hunter2@b/", want: "http://a:80/x,https://[REDACTED]@b/", n: 1},
		{name: "mysql", in: "open bob:hunter2@tcp(db:3306)/app", want: "open [REDACTED]@tcp(db:3306)/app", n: 1},

		{name: "private key", in: "a\n" + pem + "\n" + b64 + "\n" + b64 + "\nabc=\n" + end + "\nb", want: "a\n[REDACTED]\nb", n: 1},
		{name: "private key with a log prefix", in: "12:00 I " + pem + "\n12:00 I " + b64 + "\n12:00 I abc=\n12:00 I " + end, want: "12:00 I [REDACTED]", n: 1},
		{name: "private key in json", in: `{"private_key":"` + pem + `\n` + b64 + `\n` + end + `\n","id":"x"}`, gone: []string{"MIIE"}, n: 1},
		{name: "private key without its end", in: pem + "\nProc-Type: 4,ENCRYPTED\n\n" + b64 + "\nabc=\nnext line", want: "[REDACTED]\nnext line", n: 1},
		{name: "private key without its beginning", in: "first line!\n" + b64 + "\nabc=\n" + end + "\nnext", want: "first line!\n[REDACTED]\nnext", n: 1},
		{name: "the middle of a private key", in: b64 + "\n" + b64 + "\n" + b64, want: "[REDACTED]", n: 1},
		{name: "openssh", in: "-----BEGIN OPENSSH PRIVATE " + "KEY-----\nx\n-----END OPENSSH PRIVATE " + "KEY-----", want: "[REDACTED]", n: 1},

		{name: "aws", in: "id " + shape("AKIA", "IOSFODNN7EXAMPLE"), want: "id [REDACTED]", n: 1},
		{name: "google", in: "k " + shape("AIza", strings.Repeat("a1B2c", 7)), want: "k [REDACTED]", n: 1},
		{name: "github", in: shape("ghp_", strings.Repeat("a1", 18)) + " " + shape("github_pat_", strings.Repeat("a1", 18)), want: "[REDACTED] [REDACTED]", n: 2},
		{name: "gitlab", in: shape("glpat-", strings.Repeat("a1", 10)), want: "[REDACTED]", n: 1},
		{name: "slack", in: shape("xoxb-", "1234567890-abc") + " https://" + shape("hooks.slack.com/", "services/T0/B0/xyz"), gone: []string{"1234567890", "xyz"}, n: 2},
		{name: "stripe", in: shape("sk_", "live_", "a1b2c3d4e5f6"), want: "[REDACTED]", n: 1},
		{name: "vault", in: shape("hvs.", strings.Repeat("a1", 12)), want: "[REDACTED]", n: 1},
	} {
		got, n := Redact(c.in)
		for _, g := range c.gone {
			if strings.Contains(got, g) {
				t.Errorf("%s: %q is left in %q", c.name, g, got)
			}
		}
		if c.want != "" && got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		if n != c.n {
			t.Errorf("%s: %d redacted, want %d: %q", c.name, n, c.n, got)
		}
		if again, n := Redact(got); n != 0 || again != got {
			t.Errorf("%s: a second time changes it: %q", c.name, again)
		}
	}
}

func TestRedactLeaves(t *testing.T) {
	for _, s := range []string{
		"",
		"GET http://10.0.0.1:8080/healthz 200 12ms",
		"Access denied for user 'app'@'10.1.2.3' (using password: YES)",
		`MountVolume.SetUp failed for volume "db-secret" : secret "db-secret" not found`,
		`MountVolume.SetUp failed for volume "token" : failed to fetch token: context deadline exceeded`,
		"couldn't find key password in Secret default/db",
		"Secret db has no key password",
		"variables of app: DB_PASSWORD changed, API_TOKEN added",
		"secret db-creds was updated 5m ago, after the pod started: the old values may still be in use",
		"failed to get credentials: exit status 1",
		"invalid token: unexpected end of input",
		"usage tokens: 512 max_tokens=100 token_count=3 expires_in=3600",
		"bypass: on, compass=3, tokenizer=fast, passwordless=true",
		"secretName: web-tls",
		"PWD=/app HOME=/root",
		`{"token":null,"level":"error","msg":"no session"}`,
		"password=${DB_PASSWORD} token=$(TOKEN) secret={{ .Values.secret }}",
		"password: ******** and <redacted>",
		"DB_PASSWORD:  <set to the key 'password' in secret 'db'>  Optional: false",
		"password=",
		"if token == nil {",
		`{"password":null,"token":""}`,
		"failed to refresh token: context deadline exceeded",
		"token: not found", "the password is incorrect", "token is expired", "flag --token is required", "password authentication failed for user",
		"auth: login failed", "authorizer: allow, author=bob, secretary: ann",
		"token-refresher: starting", "api-token-service:8080 ready",
		"AUTH_TYPE=basic TOKEN_FILE=/var/run/x secretKeyRef: db passwordPolicy=strict",
		"pulled registry:5000/web@sha256:0a1b2c web:1@sha256:0a1b2c oci://registry:5000/web@sha256:0a1b2c",
		"email:bob@example.com git@github.com:x/y.git",
		"name: web\nvalue: 3",
		"secret:\n  name: db\n  optional: true",
		"basic authentication is not enabled, use bearer authentication",
		"clone ssh://git@github.com/x/y.git",
		"mail bob@example.com http://example.com/a@b http://h:8080/a?m=bob@x.y",
		"docker run --user 1000:1000 app",
		"image registry.example/web@sha256:" + strings.Repeat("0a1b2c3d", 8),
		strings.Repeat("0a1b2c3d", 8) + "\n" + strings.Repeat("4e5f6a7b", 8),
		"0/3 nodes are available: 3 Insufficient cpu.",
		"panic: runtime error: index out of range [5] with length 3",
		"uid 6f1c9c1e-2c5b-4b57-9a39-2b3f1f2f3a4b rs web-5d4f8c7b9",
	} {
		if got, n := Redact(s); got != s || n != 0 {
			t.Errorf("%q became %q (%d)", s, got, n)
		}
	}
}

// A line may be as long as a log is: the time must grow with it, no more.
func TestRedactIsLinear(t *testing.T) {
	for _, s := range []string{"password:[", `"password":{`, "token: error ", "a:b@", "://a:80/", "token is not ", "password", "x", "key: ", `name: password value: "`, "password=a ", "--password ", "<password>", "jdbc:a", "mysql -a", "secret key ", `\`, "bearer ", "=", "-p "} {
		start := time.Now()
		Redact(strings.Repeat(s, 10_000/len(s)))
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%q repeated took %s", s, d)
		}
	}
}

func FuzzRedact(f *testing.F) {
	for _, s := range []string{`password="\`, "token:[", `"secret":{`, "-----BEGIN PRIVATE KEY-----", "password: |\n x", `\"auth\":\"`, "pwd=b'"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { Redact(s) })
}

package testdb

import (
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Let the server's admin tools provision an empty database. This avoids a
// shared schema, hardcoded search paths, and ever running migrations in the
// source database. Only the random database created here can be removed.
func isolatedDatabase(t testing.TB, dsn string) string {
	t.Helper()
	name := "gateway_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	env := os.Environ()
	maintenance := dsn
	target := dsn + " dbname=" + name
	if strings.Contains(dsn, "://") {
		u, err := url.Parse(dsn)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			t.Fatal("unsupported TEST_DATABASE_URL")
		}
		if pw, ok := u.User.Password(); ok {
			env = append(env, "PGPASSWORD="+pw)
			u.User = url.User(u.User.Username())
		}
		q := u.Query()
		if q.Has("password") {
			env = append(env, "PGPASSWORD="+q.Get("password"))
			q.Del("password")
		}
		u.RawQuery = q.Encode()
		maintenance = u.String()
		u, _ = url.Parse(dsn)
		q = u.Query()
		q.Del("dbname")
		u.RawQuery = q.Encode()
		u.Path = "/" + name
		target = u.String()
	}
	if strings.Contains(strings.ToLower(maintenance), "password") {
		t.Fatal("use TEST_DATABASE_URL with URI userinfo or a password file")
	}
	run := func(tool string) error {
		cmd := exec.Command(tool, "--no-password", "--maintenance-db="+maintenance, name)
		cmd.Env = env
		return cmd.Run()
	}
	if err := run("createdb"); err != nil {
		t.Fatalf("create isolated test database (requires createdb and CREATEDB): %v", err)
	}
	t.Cleanup(func() {
		if err := run("dropdb"); err != nil {
			t.Errorf("drop test database %s: %v", name, err)
		}
	})
	return target
}

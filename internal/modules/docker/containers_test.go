// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"slices"
	"testing"
)

// A command keeps everything but the values of secret flags, of secret
// KEY=value arguments, the passwords of URLs and the clients' short forms;
// no argument that is not such a value is masked.
func TestMaskCommand(t *testing.T) {
	const m = masked
	for _, tc := range []struct{ in, want []string }{
		{nil, []string{}},
		{[]string{"nginx", "-g", "daemon off;"}, []string{"nginx", "-g", "daemon off;"}},
		// Flags that end in a secret, with the value after "=" or next.
		{[]string{"redis-server", "--requirepass", "x", "--port", "6379"}, []string{"redis-server", "--requirepass", m, "--port", "6379"}},
		{[]string{"redis-server", "--masterauth", "x"}, []string{"redis-server", "--masterauth", m}},
		{[]string{"app", "--password=x", "--token", "y", "-api-key", "z"}, []string{"app", "--password=" + m, "--token", m, "-api-key", m}},
		{[]string{"app", "--db-password", "v", "--api-key=v", "--pwd", "x", "--db-pass", "x"},
			[]string{"app", "--db-password", m, "--api-key=" + m, "--pwd", m, "--db-pass", m}},
		{[]string{"app", "--otp", "123456", "--pin=1234", "--connection-string", "Server=h;Password=x"},
			[]string{"app", "--otp", m, "--pin=" + m, "--connection-string", m}},
		// KEY=value arguments with a secret KEY.
		{[]string{"MYSQL_ROOT_PASSWORD=x", "DB_PASSWORD_FILE=/run/secrets/db", "TZ=UTC", "API_KEY=k"},
			[]string{"MYSQL_ROOT_PASSWORD=" + m, "DB_PASSWORD_FILE=/run/secrets/db", "TZ=UTC", "API_KEY=" + m}},
		{[]string{"NAME_PWD=x", "MYSQL_PWD=x", "DB_PWD=x", "ERROR_CODE=3", "AUTH_METHOD=md5"},
			[]string{"NAME_PWD=" + m, "MYSQL_PWD=" + m, "DB_PWD=" + m, "ERROR_CODE=3", "AUTH_METHOD=md5"}},
		// The password of a URL, wherever it is.
		{[]string{"DATABASE_URL=postgres://u:pw@h/db"}, []string{"DATABASE_URL=postgres://u:" + m + "@h/db"}},
		{[]string{"app", "postgres://u:pw@h/db", "--db-url", "mysql://r:pw@h/x", "--dsn-url=redis://:pw@h:6379"},
			[]string{"app", "postgres://u:" + m + "@h/db", "--db-url", "mysql://r:" + m + "@h/x", "--dsn-url=redis://:" + m + "@h:6379"}},
		{[]string{"redis-cli", "-u", "redis://default:pw@h:6379"}, []string{"redis-cli", "-u", "redis://default:" + m + "@h:6379"}},
		{[]string{"git", "clone", "https://u@h/r.git"}, []string{"git", "clone", "https://u@h/r.git"}},
		{[]string{"curl", "https://h/a?token=x"}, []string{"curl", "https://h/a?token=x"}},
		// The MySQL and MariaDB clients: "-p<password>", not "-p" alone
		// or "--password" without "=", which ask for it.
		{[]string{"mysql", "-uroot", "-psecret", "app"}, []string{"mysql", "-uroot", "-p" + m, "app"}},
		{[]string{"mysql", "-p", "app"}, []string{"mysql", "-p", "app"}},
		{[]string{"mysql", "--password", "app"}, []string{"mysql", "--password", "app"}},
		{[]string{"mysql", "--pass", "app", "--password=x"}, []string{"mysql", "--pass", "app", "--password=" + m}},
		{[]string{"/usr/bin/mysqldump", "-ps", "--all-databases"}, []string{"/usr/bin/mysqldump", "-p" + m, "--all-databases"}},
		{[]string{"mariadb-dump", "-ps"}, []string{"mariadb-dump", "-p" + m}},
		{[]string{"mysqladmin", "-P3306", "-ps", "ping"}, []string{"mysqladmin", "-P3306", "-p" + m, "ping"}},
		{[]string{"env", "mariadb", "-ps"}, []string{"env", "mariadb", "-p" + m}},
		// mysqld, the server, and other programs: "-p" is no password.
		{[]string{"mysqld", "-psecret"}, []string{"mysqld", "-psecret"}},
		{[]string{"app", "-psecret", "-p", "8080"}, []string{"app", "-psecret", "-p", "8080"}},
		// redis-cli takes the password after "-a".
		{[]string{"redis-cli", "-a", "s3cret", "PING"}, []string{"redis-cli", "-a", m, "PING"}},
		{[]string{"redis-cli", "-a", "--no-auth-warning"}, []string{"redis-cli", "-a", "--no-auth-warning"}},
		{[]string{"redis-cli", "--askpass", "PING"}, []string{"redis-cli", "--askpass", "PING"}},
		{[]string{"app", "-a", "x"}, []string{"app", "-a", "x"}},
		// Flags that take no secret or no value, a flag after a secret
		// flag, and a secret flag as the last argument.
		{[]string{"docker", "login", "--password-stdin", "--verbose"}, []string{"docker", "login", "--password-stdin", "--verbose"}},
		{[]string{"--no-password", "image"}, []string{"--no-password", "image"}},
		{[]string{"--skip-password", "image", "--no-password=true"}, []string{"--skip-password", "image", "--no-password=true"}},
		{[]string{"--bypass", "proxy.local", "--compass", "north"}, []string{"--bypass", "proxy.local", "--compass", "north"}},
		{[]string{"--password-file", "/p", "--token-ttl", "30"}, []string{"--password-file", "/p", "--token-ttl", "30"}},
		{[]string{"--key-file", "/k", "--secret"}, []string{"--key-file", "/k", "--secret"}},
		{[]string{"--key", "k", "--code", "3"}, []string{"--key", "k", "--code", "3"}},
		{[]string{"--password", "--verbose", "x"}, []string{"--password", "--verbose", "x"}},
		{[]string{"--token", "-", "x"}, []string{"--token", "-", "x"}},
	} {
		if got := maskCommand(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}

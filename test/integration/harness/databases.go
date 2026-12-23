package harness

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/db"
)

// Databases owns a package's disposable server. Each New call returns a fresh
// database for one service environment. Tests that stop PostgreSQL or exercise
// pg_cron use StartPostgres instead.
type Databases struct {
	once   sync.Once
	server Postgres
	admin  *sql.DB
	clones atomic.Int64
}

var postgresStarts, setupNanos, cleanupNanos atomic.Int64

func recordDuration(total *atomic.Int64, start time.Time) {
	total.Add(time.Since(start).Nanoseconds())
}

// Run owns the server through all test cleanups, including failed setup.
func (d *Databases) Run(m *testing.M) int {
	code := m.Run()
	if d.admin != nil {
		if err := d.admin.Close(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	if err := d.server.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	fmt.Printf("PostgreSQL starts=%d clones=%d setup=%s cleanup=%s\n",
		postgresStarts.Load(), d.clones.Load(), time.Duration(setupNanos.Load()), time.Duration(cleanupNanos.Load()))
	return code
}

func (d *Databases) prepare(t *testing.T) {
	t.Helper()
	d.server.start(t)
	d.server.ApplySchema(t, "pin_glide")

	defer recordDuration(&setupNanos, time.Now())
	admin, err := db.Open(t.Context(), d.server.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if d.admin == nil {
			_ = admin.Close()
		}
	}()
	// pg_cron's launcher keeps pin_glide connected, so it cannot itself be
	// cloned. Copy only the shipped application schema into an idle template.
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE app_template"); err != nil {
		t.Fatal(err)
	}
	dockerOutput(t, "exec", d.server.container, "bash", "-o", "pipefail", "-c",
		"pg_dump -U pin_glide -d pin_glide --schema-only --schema=pin_glide | psql -Xq -U pin_glide -d app_template -v ON_ERROR_STOP=1")
	if _, err := admin.ExecContext(t.Context(), "ALTER DATABASE app_template ALLOW_CONNECTIONS false"); err != nil {
		t.Fatal(err)
	}
	d.admin = admin
}

// New registers database removal before the caller opens pools and services,
// so their cleanups run first and leaked connections fail the test.
func (d *Databases) New(t *testing.T) string {
	t.Helper()
	d.once.Do(func() { d.prepare(t) })
	if d.admin == nil {
		t.Fatal("PostgreSQL template setup failed earlier in this package")
	}

	defer recordDuration(&setupNanos, time.Now())
	name := fmt.Sprintf("test_%d", d.clones.Add(1))
	if _, err := d.admin.ExecContext(t.Context(), "CREATE DATABASE "+name+" TEMPLATE app_template"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer recordDuration(&cleanupNanos, time.Now())
		if _, err := d.admin.Exec("DROP DATABASE " + name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	u, err := url.Parse(d.server.DSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

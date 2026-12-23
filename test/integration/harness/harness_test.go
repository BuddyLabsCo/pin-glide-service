package harness

import (
	"os"
	"os/exec"
	"testing"

	"github.com/BuddyLabsCo/pin-glide-service/internal/db"
)

func TestPostgresStopRemovesAnonymousVolume(t *testing.T) {
	postgres := StartPostgres(t)
	volume := dockerOutput(t, "inspect", "--format", "{{range .Mounts}}{{.Name}}{{end}}", postgres.container)
	if volume == "" {
		t.Fatal("disposable PostgreSQL has no anonymous data volume")
	}

	if err := postgres.Stop(); err != nil {
		t.Fatalf("stop disposable PostgreSQL: %v", err)
	}
	if err := exec.Command("docker", "volume", "inspect", volume).Run(); err == nil {
		_ = exec.Command("docker", "volume", "rm", "--force", volume).Run()
		t.Fatalf("disposable PostgreSQL volume %s remains after Stop", volume)
	}
}

var databases Databases

func TestMain(m *testing.M) {
	os.Exit(databases.Run(m))
}

func TestDatabasesIsolateRowsAndSchemaChanges(t *testing.T) {
	first, err := db.Open(t.Context(), databases.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if _, err := first.ExecContext(t.Context(), `INSERT INTO pin_glide.identity_accounts (id, issuer, subject)
		VALUES ('only-here', 'test', gen_random_uuid());
		ALTER TABLE pin_glide.identity_accounts ADD COLUMN test_marker boolean`); err != nil {
		t.Fatal(err)
	}

	second, err := db.Open(t.Context(), databases.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	var dirty bool
	if err := second.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT FROM pin_glide.identity_accounts)
		OR EXISTS (SELECT FROM information_schema.columns WHERE table_schema = 'pin_glide'
		AND table_name = 'identity_accounts' AND column_name = 'test_marker')`).Scan(&dirty); err != nil {
		t.Fatal(err)
	}
	if dirty {
		t.Fatal("a new database inherited rows or schema changes from another environment")
	}
}

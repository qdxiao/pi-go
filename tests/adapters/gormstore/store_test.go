package gormstore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/adapters/gormstore"
	"github.com/qdxiao/pi-go/tests/contracts"
	"gorm.io/gorm/logger"
)

func factory(driver, dsn string) func(*testing.T) pi.StateStore {
	return func(t *testing.T) pi.StateStore {
		t.Helper()
		if driver == "sqlite" {
			dsn = filepath.Join(t.TempDir(), "state.db") + "?_busy_timeout=5000&_journal_mode=WAL"
		}
		s, e := gormstore.Open(driver, dsn)
		if e != nil {
			t.Fatal(e)
		}
		s.DB().Logger = logger.Default.LogMode(logger.Silent)
		if e = s.Migrate(context.Background()); e != nil {
			t.Fatal(e)
		}
		db, e := s.DB().DB()
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = db.Close() })
		return s
	}
}
func TestSQLContracts(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			dsn := ""
			switch driver {
			case "postgres":
				dsn = os.Getenv("PI_GO_POSTGRES_DSN")
			case "mysql":
				dsn = os.Getenv("PI_GO_MYSQL_DSN")
			}
			if driver != "sqlite" && dsn == "" {
				t.Skip("set PI_GO_" + driver + "_DSN to test external SQL")
			}
			f := factory(driver, dsn)
			// External DBs must be dedicated disposable databases. Remove adapter
			// tables between factories, after previously opened stores were closed.
			if driver != "sqlite" {
				f = func(t *testing.T) pi.StateStore {
					s := factory(driver, dsn)(t).(*gormstore.Store)
					for _, table := range []string{"pi_go_runs", "pi_go_sessions"} {
						if e := s.DB().Exec("DELETE FROM " + table).Error; e != nil {
							t.Fatal(e)
						}
					}
					return s
				}
			}
			t.Run("state", func(t *testing.T) { contracts.State(t, f) })
			t.Run("admin", func(t *testing.T) { contracts.Administrative(t, f) })
			t.Run("sessions", func(t *testing.T) { contracts.Sessions(t, f) })
			t.Run("session_control", func(t *testing.T) { contracts.SessionControl(t, f) })
			t.Run("contexts", func(t *testing.T) { contracts.Contexts(t, f) })
			t.Run("tool_results", func(t *testing.T) { contracts.ToolResults(t, f) })
			t.Run("enterprise", func(t *testing.T) { contracts.Enterprise(t, f) })
		})
	}
}
func TestDurableReopenAndFutureSchema(t *testing.T) {
	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "reopen.db")
	s, e := gormstore.Open("sqlite", dsn)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Migrate(ctx); e != nil {
		t.Fatal(e)
	}
	v := contracts.Ready("persist", pi.Scope{TenantID: "tenant"})
	if e = s.Create(ctx, v); e != nil {
		t.Fatal(e)
	}
	db, _ := s.DB().DB()
	if e = db.Close(); e != nil {
		t.Fatal(e)
	}
	s, e = gormstore.Open("sqlite", dsn)
	if e != nil {
		t.Fatal(e)
	}
	db, _ = s.DB().DB()
	defer db.Close()
	loaded, e := s.Load(ctx, v.Scope, v.ID)
	if e != nil || loaded.Messages[0].Content != "original" {
		t.Fatalf("%+v %v", loaded, e)
	}
	if e = s.DB().Exec("UPDATE pi_go_schema SET version = 999 WHERE id = ?", "state").Error; e != nil {
		t.Fatal(e)
	}
	if e = s.Migrate(ctx); !errors.Is(e, pi.ErrUnsupported) {
		t.Fatal(e)
	}
}

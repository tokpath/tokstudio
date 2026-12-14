// Package dbtest creates isolated PostgreSQL schemas for infrastructure tests.
package dbtest

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func New(t *testing.T) *gorm.DB {
	t.Helper()
	url := os.Getenv("TOKENHUB_DATABASE_URL")
	if url == "" {
		t.Skip("PostgreSQL integration requires TOKENHUB_DATABASE_URL")
	}
	admin, err := gorm.Open(postgres.Open(url), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		t.Fatal(err)
	}
	schema := "infra_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(fmt.Errorf("cleanup schema: %w", err))
		}
		_ = adminSQL.Close()
	})
	return Attach(t, schema)
}

// Attach lets process-loss tests reopen a parent's private schema without
// granting a subprocess ownership of creation or cleanup.
func Attach(t *testing.T, schema string) *gorm.DB {
	t.Helper()
	if !regexp.MustCompile(`^infra_[0-9a-f]{32}$`).MatchString(schema) {
		t.Fatal("isolated parent schema required")
	}
	config, err := pgx.ParseConfig(os.Getenv("TOKENHUB_DATABASE_URL"))
	if err != nil {
		t.Fatal("invalid isolated database connection")
	}
	config.RuntimeParams["search_path"] = schema
	sqlDB := stdlib.OpenDB(*config)
	sqlDB.SetMaxOpenConns(20)
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})
	return gdb
}

// Package testpg starts a throwaway Postgres loaded with the bot's real schema
// (testdata/bot_schema.sql) for the panel's tests.
package testpg

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Root returns the admin-panel module directory.
func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

// Start boots Postgres as the "mensa" owner, creates the bot's schema, and returns the
// owner's DSN. Like the bot's suites, a missing Docker daemon is an error for TestMain to
// turn into skips.
func Start(ctx context.Context) (dsn string, terminate func(), err error) {
	c, err := postgres.Run(ctx, "postgres:16-alpine",
		postgres.WithDatabase("mensa"), postgres.WithUsername("mensa"), postgres.WithPassword("mensa"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)),
	)
	if err != nil {
		return "", nil, fmt.Errorf("starting postgres: %w", err)
	}
	terminate = func() { _ = testcontainers.TerminateContainer(c, testcontainers.StopTimeout(10*time.Second)) }
	dsn, err = c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		terminate()
		return "", nil, err
	}
	schema, err := os.ReadFile(filepath.Join(Root(), "testdata", "bot_schema.sql"))
	if err != nil {
		terminate()
		return "", nil, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		terminate()
		return "", nil, err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, string(schema)); err != nil {
		terminate()
		return "", nil, fmt.Errorf("loading the bot schema: %w", err)
	}
	return dsn, terminate, nil
}

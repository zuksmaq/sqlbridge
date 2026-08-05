//go:build integration

// Package dbtest starts real database engines in containers for the
// integration-tagged suites, so that the protocol assumptions this module rests
// on are checked rather than believed.
//
// Tests never run against a real production, development or test instance: a
// suite needing live credentials rots, leaks, and fails for reasons unrelated to
// the code.
package dbtest

import (
	"context"
	"testing"

	tcmssql "github.com/testcontainers/testcontainers-go/modules/mssql"
)

// sqlServerImage is the engine the SQL Server suite runs against.
const sqlServerImage = "mcr.microsoft.com/mssql/server:2022-latest"

// SQLServerPassword is the sa password the container is started with. SQL Server
// rejects a weak one, so this is not shortened.
const SQLServerPassword = "Sqlbridge-integration-1"

// SQLServer starts a SQL Server container and returns the host and mapped port
// to reach it. The container is terminated when the test finishes.
func SQLServer(t *testing.T) (host string, port int) {
	t.Helper()

	container, err := tcmssql.Run(t.Context(), sqlServerImage,
		tcmssql.WithAcceptEULA(),
		tcmssql.WithPassword(SQLServerPassword))
	if err != nil {
		t.Fatalf("starting the sql server container: %v", err)
	}
	t.Cleanup(func() {
		// t.Context is already cancelled by the time cleanups run.
		if err := container.Terminate(context.Background()); err != nil {
			t.Errorf("terminating the sql server container: %v", err)
		}
	})

	host, err = container.Host(t.Context())
	if err != nil {
		t.Fatalf("reading the container host: %v", err)
	}

	mapped, err := container.MappedPort(t.Context(), "1433/tcp")
	if err != nil {
		t.Fatalf("reading the container port: %v", err)
	}

	return host, int(mapped.Num())
}

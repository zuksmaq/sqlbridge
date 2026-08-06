//go:build integration

package dbtest

import (
	"context"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// oracleImage is the engine the Oracle suite runs against. There is no official
// testcontainers module for Oracle, so this is a generic container.
//
// It is 23ai, and production is likely older, so what this suite proves is the
// driver and the oracle package against 23ai rather than against the server
// anyone deploys to. The out parameter and cursor behaviour is the part worth
// confirming against a real instance before trusting it in anger.
//
// The image also has no ARM build, so the Oracle suite cannot run on Apple
// silicon; anyone on that hardware runs the default suite only.
const oracleImage = "gvenzl/oracle-free:23-slim-faststart"

// The identity the container's application user is created with. Oracle owns
// the schema of whoever connects, so the tests create their tables here rather
// than as a privileged user.
const (
	OracleUser     = "sqlbridge"
	OraclePassword = "Sqlbridge-integration-1"
	OracleService  = "FREEPDB1"
)

// oracleReady is the line the image logs once the database is open for
// business. Waiting on the port instead would be wrong: the listener answers
// long before the database will accept a session.
const oracleReady = "DATABASE IS READY TO USE!"

// oracleStartup is how long to wait for that line. The image takes about a
// minute, so this is room to be slow rather than a budget to spend; the pull is
// not part of it, and the suite's own timeout is 20 minutes.
//
// It is applied as the wait strategy's deadline rather than through the
// strategy's own WithStartupTimeout, because WithWaitStrategy would then cap the
// whole wait at its own sixty seconds and this container cannot start that fast.
const oracleStartup = 5 * time.Minute

// Oracle starts an Oracle container and returns the host and mapped port to
// reach it. The container is terminated when the test finishes.
func Oracle(t *testing.T) (host string, port int) {
	t.Helper()

	container, err := testcontainers.Run(t.Context(), oracleImage,
		testcontainers.WithExposedPorts("1521/tcp"),
		testcontainers.WithEnv(map[string]string{
			// ORACLE_PASSWORD is the SYS and SYSTEM password, which the image
			// requires even though nothing here connects as either.
			"ORACLE_PASSWORD":   OraclePassword,
			"APP_USER":          OracleUser,
			"APP_USER_PASSWORD": OraclePassword,
		}),
		testcontainers.WithWaitStrategyAndDeadline(oracleStartup, wait.ForLog(oracleReady)))
	if err != nil {
		t.Fatalf("starting the oracle container: %v", err)
	}
	t.Cleanup(func() {
		// t.Context is already cancelled by the time cleanups run.
		if err := container.Terminate(context.Background()); err != nil {
			t.Errorf("terminating the oracle container: %v", err)
		}
	})

	host, err = container.Host(t.Context())
	if err != nil {
		t.Fatalf("reading the container host: %v", err)
	}

	mapped, err := container.MappedPort(t.Context(), "1521/tcp")
	if err != nil {
		t.Fatalf("reading the container port: %v", err)
	}

	return host, int(mapped.Num())
}

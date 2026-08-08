package mssql_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/zuksmaq/sqlbridge/mssql"
)

// The three operations: a query read for its rows, a command run for its
// effect, and a procedure call.
func Example() {
	ctx := context.Background()

	db, err := mssql.New(ctx, mssql.Config{
		Host:     "sqlserver.internal",
		Database: "sales",
		User:     "app",
		Password: os.Getenv("SQLSERVER_PASSWORD"),
	})
	if err != nil {
		log.Fatalf("opening the pool: %v", err)
	}
	defer db.Close()

	// A query. The iterator closes the rows however the loop ends, so there
	// is no Close to forget and a break cannot leak a connection. A failure
	// arrives on the first iteration rather than at the call site.
	for rows, err := range db.Query(ctx,
		"SELECT id, name FROM dbo.customers WHERE region = @region",
		sql.Named("region", "EMEA")) {
		if err != nil {
			log.Fatalf("reading customers: %v", err)
		}
		var (
			id   int64
			name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			log.Fatalf("scanning a customer: %v", err)
		}
		fmt.Println(id, name)
	}

	// A command, reporting the rows it affected.
	affected, err := db.Exec(ctx,
		"UPDATE dbo.customers SET region = @to WHERE region = @from",
		sql.Named("to", "EMEA"), sql.Named("from", "EU"))
	if err != nil {
		log.Fatalf("moving customers: %v", err)
	}
	fmt.Printf("moved %d customers\n", affected)

	// A procedure call. Everything it produces is a parameter, and the
	// outputs are valid the moment Call returns: no result struct, and no
	// step between the call returning and reading total.
	var (
		total  int64
		status int32
	)
	err = db.Call(ctx, "dbo.summarise_region",
		mssql.In("region", "EMEA"),
		mssql.Out("total", &total),
		mssql.ReturnStatus(&status),
		mssql.Rows(func(rows *sql.Rows) error {
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					return err
				}
				fmt.Println(line)
			}
			return rows.Err()
		}))
	switch {
	case errors.Is(err, mssql.ErrProcedureRaised):
		// A rejection the procedure raised on purpose, not an outage.
		log.Printf("the region was rejected: %v", err)
	case err != nil:
		log.Fatalf("summarising: %v", err)
	default:
		fmt.Println(total, status)
	}
}

// The same three operations inside one transaction, which is what a procedure
// guarding on @@TRANCOUNT needs. There is no Commit to forget: returning nil
// commits and returning an error rolls back.
func ExampleDB_Tx() {
	ctx := context.Background()

	db, err := mssql.New(ctx, mssql.Config{
		Host:     "sqlserver.internal",
		Database: "sales",
		User:     "app",
		Password: os.Getenv("SQLSERVER_PASSWORD"),
	})
	if err != nil {
		log.Fatalf("opening the pool: %v", err)
	}
	defer db.Close()

	// The context the function is handed carries the deadline bounding the whole
	// transaction, so it is the one its operations should run under.
	var batch []int64
	err = db.Tx(ctx, nil, func(ctx context.Context, tx *mssql.Tx) error {
		sink := mssql.Rows(func(rows *sql.Rows) error {
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					return err
				}
				batch = append(batch, id)
			}
			return rows.Err()
		})
		return tx.Call(ctx, "dbo.take_batch", sink)
	})
	if err != nil {
		log.Fatalf("taking a batch: %v", err)
	}
	fmt.Printf("took %d messages\n", len(batch))
}

// A transaction another package owns. Nothing here commits or rolls it back, so
// the work below and the outbox row it causes land together or not at all.
func ExampleDB_WrapTx() {
	ctx := context.Background()

	db, err := mssql.New(ctx, mssql.Config{
		Host:     "sqlserver.internal",
		Database: "sales",
		User:     "app",
		Password: os.Getenv("SQLSERVER_PASSWORD"),
	})
	if err != nil {
		log.Fatalf("opening the pool: %v", err)
	}
	defer db.Close()

	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		log.Fatalf("beginning a transaction: %v", err)
	}
	defer tx.Rollback()

	if _, err := db.WrapTx(tx).Exec(ctx,
		"UPDATE dbo.customers SET region = @to WHERE id = @id",
		sql.Named("to", "EMEA"), sql.Named("id", 1)); err != nil {
		log.Fatalf("moving a customer: %v", err)
	}

	// ... outbox.Enqueue(ctx, tx, event) ...

	if err := tx.Commit(); err != nil {
		log.Fatalf("committing: %v", err)
	}
}

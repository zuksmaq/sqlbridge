package oracle_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/zuksmaq/sqlbridge/oracle"
)

// The three operations: a query read for its rows, a command run for its
// effect, and a procedure call.
func Example() {
	ctx := context.Background()

	db, err := oracle.New(ctx, oracle.Config{
		Host:     "oracle.internal",
		Service:  "SALES",
		User:     "app",
		Password: os.Getenv("ORACLE_PASSWORD"),
	})
	if err != nil {
		log.Fatalf("opening the pool: %v", err)
	}
	defer db.Close()

	// A query. The iterator closes the rows however the loop ends, so there
	// is no Close to forget and a break cannot leak a connection. A failure
	// arrives on the first iteration rather than at the call site.
	for rows, err := range db.Query(ctx,
		"SELECT id, name FROM customers WHERE region = :region",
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
		"UPDATE customers SET region = :to WHERE region = :from",
		sql.Named("to", "EMEA"), sql.Named("from", "EU"))
	if err != nil {
		log.Fatalf("moving customers: %v", err)
	}
	fmt.Printf("moved %d customers\n", affected)

	// A procedure call. This package synthesises the anonymous block, so no
	// caller writes BEGIN or END, and a cursor is Oracle's only way for a
	// procedure to return rows.
	var (
		total   int64
		summary string
	)
	err = db.Call(ctx, "sales_pkg.summarise_region",
		oracle.In("region", "EMEA"),
		oracle.Out("total", &total),
		oracle.Out("summary", &summary, oracle.Size(8000)),
		oracle.Cursor("lines", func(rows *sql.Rows) error {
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
	case errors.Is(err, oracle.ErrProcedureRaised):
		// A rejection the procedure raised on purpose, not an outage.
		log.Printf("the region was rejected: %v", err)
	case err != nil:
		log.Fatalf("summarising: %v", err)
	default:
		fmt.Println(total, summary)
	}
}

// The same three operations inside one transaction. There is no Commit to
// forget: returning nil commits and returning an error rolls back.
//
// A cursor needs a transaction this package began, which is what DB.Tx gives.
// On one from DB.WrapTx a cursor is refused, because a session broken while
// fetching it could not then be kept out of the pool.
func ExampleDB_Tx() {
	ctx := context.Background()

	db, err := oracle.New(ctx, oracle.Config{
		Host:     "oracle.internal",
		Service:  "SALES",
		User:     "app",
		Password: os.Getenv("ORACLE_PASSWORD"),
	})
	if err != nil {
		log.Fatalf("opening the pool: %v", err)
	}
	defer db.Close()

	// The context the function is handed carries the deadline bounding the whole
	// transaction, so it is the one its operations should run under.
	var batch []int64
	err = db.Tx(ctx, nil, func(ctx context.Context, tx *oracle.Tx) error {
		if _, err := tx.Exec(ctx,
			"UPDATE app.batches SET taken_at = SYSTIMESTAMP WHERE id = :id",
			sql.Named("id", 1)); err != nil {
			return err
		}
		return tx.Call(ctx, "app.take_batch",
			oracle.Cursor("result", func(rows *sql.Rows) error {
				for rows.Next() {
					var id int64
					if err := rows.Scan(&id); err != nil {
						return err
					}
					batch = append(batch, id)
				}
				return rows.Err()
			}))
	})
	if err != nil {
		log.Fatalf("taking a batch: %v", err)
	}
	fmt.Printf("took %d messages\n", len(batch))
}

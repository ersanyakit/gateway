// Command gateway-db runs one maintenance operation without starting the
// gateway, blockchain clients, signers or workers.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"core/repositories"
	"core/services/database"
	"core/services/dbmigrations"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) != 1 || (args[0] != "verify" && args[0] != "migrate" && args[0] != "rebuild-balances") {
		return errors.New("usage: gateway-db verify | migrate | rebuild-balances")
	}
	if err := dbmigrations.Validate(); err != nil {
		return err
	}
	version, err := dbmigrations.LatestID()
	if err != nil {
		return err
	}
	if err = database.InitDB(); err != nil {
		return err
	}
	db := database.DB
	pool, err := db.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	if args[0] == "migrate" {
		if err = database.EnableExtensions(ctx, db, map[string]string{"uuid-ossp": "public"}); err != nil {
			return err
		}
		if err = database.ApplyGORMMigrations(ctx, db); err != nil {
			return err
		}
	} else if err = database.VerifySchema(ctx, db); err != nil {
		return err
	}

	if args[0] == "rebuild-balances" {
		count, err := repositories.NewLedgerRepo(db).RebuildBalanceProjections(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("Rebuilt %d ledger balance projections\n", count)
	}
	fmt.Printf("Verified schema %s\n", version)
	return nil
}

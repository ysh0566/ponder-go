package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/store"
)

func check(maximum int) error {
	cfg, err := config.ParseSourceConfiguration([]byte(fmt.Sprintf(`{"database":{"kind":"postgres","poolConfig":{"max":%d}}}`, maximum)))
	if err != nil {
		return err
	}
	pre, err := config.BuildSourcePre(cfg, "")
	if err != nil {
		return err
	}
	fmt.Println("Go build poolConfig.max", pre.DatabaseConfig.PoolConfig["max"])
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.OpenPostgres(ctx, os.Getenv("PONDER_TEST_POSTGRES"))
	if err != nil {
		return err
	}
	defer db.Close()
	var held []store.Transaction
	defer func() {
		for _, tx := range held {
			_ = tx.Rollback(context.Background())
		}
	}()
	for range 8 {
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		held = append(held, tx)
	}
	wait, expire := context.WithTimeout(ctx, time.Second)
	defer expire()
	tx, err := db.Begin(wait)
	if err == nil {
		_ = tx.Rollback(ctx)
		return errors.New("unexpected ninth concurrent transaction")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if err := held[7].Rollback(ctx); err != nil {
		return err
	}
	held = held[:7]
	tx, err = db.Begin(ctx)
	if err != nil {
		return err
	}
	fmt.Println("8 held; ninth reached context deadline; retry acquired a connection after releasing one")
	return tx.Rollback(ctx)
}

func main() {
	for _, maximum := range []int{14, 32} {
		if err := check(maximum); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

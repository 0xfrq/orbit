// Command orbit-migrate applies (or reverts in development) Orbit's embedded
// PostgreSQL migrations, taking a session advisory lock for concurrency safety.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/platform/database"
)

func main() {
	down := flag.Bool("down", false, "revert all migrations (development/destructive)")
	flag.Parse()
	cfg, err := config.Load("orbit-migrate")
	if err != nil {
		slog.Error("configuration error", "error", err.Error())
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := database.Open(ctx, cfg.DatabaseURL, database.PoolOptions{MaxConns: 2, ConnectTimeout: 15 * time.Second})
	if err != nil {
		fmt.Fprintln(os.Stderr, "database connection failed:", err)
		os.Exit(1)
	}
	defer pool.Close()
	if *down {
		if cfg.IsProduction() {
			fmt.Fprintln(os.Stderr, "refusing to revert migrations in production")
			os.Exit(2)
		}
		if err := database.DownAll(ctx, pool); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "down migration failed:", err)
			os.Exit(1)
		}
		fmt.Println("all migrations reverted")
		return
	}
	ran, err := database.Migrate(ctx, pool)
	if err != nil {
		fmt.Fprintln(os.Stderr, "migration failed:", err)
		os.Exit(1)
	}
	fmt.Printf("applied %d migration(s)\n", len(ran))
}

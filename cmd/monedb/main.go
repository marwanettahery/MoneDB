// Command monedb starts the MoneDB database server.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/marwanettahery/MoneDB/internal/server"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:5433", "TCP address to listen on")
	dataDir := flag.String("data", "./data", "directory where database files are stored")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		logger.Error("cannot create data directory", "dir", *dataDir, "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(server.Config{Addr: *addr, DataDir: *dataDir}, logger)
	if err := srv.ListenAndServe(ctx); err != nil {
		logger.Error("server stopped with error", "err", err)
		stop()
		os.Exit(1) //nolint:gocritic // stop() is called explicitly above
	}
}

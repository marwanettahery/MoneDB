// Command monedb starts the MoneDB database server.
package main

import (
	"context"
	"errors"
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

	srv, err := server.New(server.Config{Addr: *addr, DataDir: *dataDir}, logger)
	if err != nil {
		logger.Error("cannot open the database", "dir", *dataDir, "err", err)
		stop()
		os.Exit(1) //nolint:gocritic // stop() is called explicitly above
	}

	serveErr := srv.ListenAndServe(ctx)
	// Close flushes the buffer pool: without it, the last writes are lost.
	if err := srv.Close(); err != nil {
		logger.Error("cannot close the database", "err", err)
		serveErr = errors.Join(serveErr, err)
	}
	if serveErr != nil {
		logger.Error("server stopped with error", "err", serveErr)
		stop()
		os.Exit(1) //nolint:gocritic // stop() is called explicitly above
	}
}

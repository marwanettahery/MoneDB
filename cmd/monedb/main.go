// Command monedb starts the MoneDB database server.
//
// Every flag has an environment variable, which gives the default of the flag
// (the flag wins when both are set). It is how a container is configured:
//
//	-addr         MONEDB_ADDR          TCP address of the database
//	-data         MONEDB_DATA_DIR      directory of the database files
//	-health-addr  MONEDB_HEALTH_ADDR   HTTP address of /healthz and /readyz (empty: no probes)
//	-checkpoint-interval  MONEDB_CHECKPOINT_INTERVAL  time between two automatic checkpoints, e.g. 30s (0: none)
//	-replication-addr  MONEDB_REPLICATION_ADDR  TCP address on which replicas connect (empty: none can)
//	-replica-of  MONEDB_REPLICA_OF  replication address of the primary to follow (empty: this is a primary)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/marwanettahery/MoneDB/internal/health"
	"github.com/marwanettahery/MoneDB/internal/server"
)

// defaultCheckpointInterval bounds the log that a restart has to read: a
// checkpoint every 30 seconds, when something was written.
const defaultCheckpointInterval = 30 * time.Second

// envOr returns the environment variable key, or def when it is empty or unset.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envDuration returns the duration in the environment variable key, or def when
// it is empty or unset. A value that is not a duration stops the program: a
// typo must not silently turn the checkpoints off.
func envDuration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", key, err)
		os.Exit(1)
	}
	return d
}

func main() {
	addr := flag.String("addr", envOr("MONEDB_ADDR", "127.0.0.1:5433"), "TCP address to listen on")
	dataDir := flag.String("data", envOr("MONEDB_DATA_DIR", "./data"), "directory where database files are stored")
	healthAddr := flag.String("health-addr", envOr("MONEDB_HEALTH_ADDR", ""),
		"HTTP address of the /healthz and /readyz probes (empty: disabled)")
	checkpointInterval := flag.Duration("checkpoint-interval",
		envDuration("MONEDB_CHECKPOINT_INTERVAL", defaultCheckpointInterval),
		"time between two automatic checkpoints (0: disabled)")
	replicationAddr := flag.String("replication-addr", envOr("MONEDB_REPLICATION_ADDR", ""),
		"TCP address on which replicas connect (empty: none can)")
	replicaOf := flag.String("replica-of", envOr("MONEDB_REPLICA_OF", ""),
		"replication address of the primary to follow (empty: this server is a primary)")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		logger.Error("cannot create data directory", "dir", *dataDir, "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The probes start before the database is opened: during the recovery,
	// /healthz answers (the process is alive) and /readyz says 503.
	probe := &health.Probe{}
	if *healthAddr != "" {
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", *healthAddr)
		if err != nil {
			logger.Error("cannot listen for the probes", "addr", *healthAddr, "err", err)
			stop()
			os.Exit(1) //nolint:gocritic // stop() is called explicitly above
		}
		logger.Info("probes listening", "addr", ln.Addr().String())
		go func() {
			if err := health.Serve(ctx, ln, probe.Handler()); err != nil {
				logger.Error("probes stopped with error", "err", err)
			}
		}()
	}

	srv, err := server.New(server.Config{
		Addr:               *addr,
		DataDir:            *dataDir,
		CheckpointInterval: *checkpointInterval,
		ReplicationAddr:    *replicationAddr,
		ReplicaOf:          *replicaOf,
	}, logger)
	if err != nil {
		logger.Error("cannot open the database", "dir", *dataDir, "err", err)
		stop()
		os.Exit(1) //nolint:gocritic // stop() is called explicitly above
	}

	// Ready from here; not ready again as soon as the shutdown starts, so that
	// no new client is sent while the database is being closed.
	probe.SetReady(true)
	context.AfterFunc(ctx, func() { probe.SetReady(false) })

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

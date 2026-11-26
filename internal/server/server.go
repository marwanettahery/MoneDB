// Package server accepts client connections and dispatches SQL queries.
//
// For now it speaks a simple line-based text protocol (one SQL statement per
// line, one response line). The goal is to replace it later with the
// PostgreSQL wire protocol (v3) so that psql and standard drivers can connect.
package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"

	"github.com/marwanettahery/MoneDB/internal/sql/parser"
)

// Config holds the server settings.
type Config struct {
	Addr    string
	DataDir string
}

// Server is a MoneDB TCP server.
type Server struct {
	cfg    Config
	logger *slog.Logger
}

// New creates a server.
func New(cfg Config, logger *slog.Logger) *Server {
	return &Server{cfg: cfg, logger: logger}
}

// ListenAndServe listens on cfg.Addr and serves connections until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.Addr, err)
	}
	s.logger.Info("MoneDB listening", "addr", ln.Addr().String(), "data", s.cfg.DataDir)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.logger.Info("shutting down")
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			s.logger.Warn("accept failed", "err", err)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, conn)
		}()
	}
}

func (s *Server) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	log := s.logger.With("remote", conn.RemoteAddr().String())
	log.Info("client connected")

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		query := scanner.Text()
		resp := s.execute(query)
		if _, err := fmt.Fprintln(conn, resp); err != nil {
			log.Warn("write failed", "err", err)
			return
		}
	}
	log.Info("client disconnected")
}

// execute runs one SQL statement and returns a one-line response.
func (s *Server) execute(query string) string {
	stmt, err := parser.Parse(query)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	// TODO: planner -> executor -> storage.
	return fmt.Sprintf("OK (parsed %T, execution not implemented yet)", stmt)
}

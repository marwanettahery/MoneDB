# MoneDB

[![CI](https://github.com/marwanettahery/MoneDB/actions/workflows/ci.yml/badge.svg)](https://github.com/marwanettahery/MoneDB/actions/workflows/ci.yml)

A relational database written from scratch in Go, inspired by PostgreSQL.

It is an educational project: every layer is written here, from the 8 KiB pages on disk
to a write-ahead log with crash recovery and physical replication to read-only replicas.

## What works

- **SQL**: `CREATE TABLE`, `INSERT`, `SELECT` (with `WHERE` using comparisons, `AND`, `OR`,
  `NOT`, `ORDER BY`, `LIMIT`/`OFFSET`), `UPDATE` and `DELETE`. Types: `INT`, `TEXT`, `BOOLEAN`.
- **Storage**: slotted pages, a disk manager, a buffer pool with eviction, and heap files.
- **Durability**: a write-ahead log (checksummed records, segment files) and ARIES-style
  recovery: analysis, redo that repeats history, and undo with compensation records.
  Checkpoints are taken automatically.
- **Replication**: physical streaming replication. A primary sends its log, only what is
  durable, to replicas that replay it into their own pages. A replica is read-only and can be
  promoted to primary.
- **Operations**: `/healthz` and `/readyz` probes, a small non-root Docker image, and flags
  that can also be set with environment variables.

## Quick start

```bash
make build      # compile ./bin/monedb and ./bin/monesql
make run        # start the server on 127.0.0.1:5433
make client     # in another terminal: interactive SQL client
make test       # tests, with the race detector
make lint       # golangci-lint
```

```
monedb=> CREATE TABLE users (id INT, name TEXT)
CREATE TABLE
monedb=> INSERT INTO users VALUES (1, 'alice'), (2, 'bob')
INSERT 2
monedb=> SELECT * FROM users ORDER BY id
```

The server speaks a simple text protocol for now: one statement per line.

## Configuration

Every flag has an environment variable that gives its default (the flag wins when both are set).

| Flag | Environment variable | Meaning |
|---|---|---|
| `-addr` | `MONEDB_ADDR` | TCP address of the database (default `127.0.0.1:5433`) |
| `-data` | `MONEDB_DATA_DIR` | directory of the database files (default `./data`) |
| `-health-addr` | `MONEDB_HEALTH_ADDR` | HTTP address of `/healthz` and `/readyz` (empty: no probes) |
| `-checkpoint-interval` | `MONEDB_CHECKPOINT_INTERVAL` | time between two automatic checkpoints (default `30s`, `0` disables) |
| `-replication-addr` | `MONEDB_REPLICATION_ADDR` | address on which replicas connect (empty: none can) |
| `-replica-of` | `MONEDB_REPLICA_OF` | replication address of the primary to follow (empty: this is a primary) |
| `-passive` | `MONEDB_PASSIVE` | wait for orders: read-only, follows nobody until it is promoted (`POST /promote`) |
| `-admin-addr` | `MONEDB_ADMIN_ADDR` | HTTP address of the administration API (empty: disabled) |

The administration API answers `GET /status` (role and log position), `POST /promote` (makes a
primary of a replica; 409 when the server is a primary already) and `POST /follow` (makes a replica
follow another primary, `{"primary": "host:5434"}`; 409 when the server is not a replica) and
`POST /fence` (the server refuses every write, for good: it is how an old primary is stopped before another
one is promoted; restart it with `-passive` to use it again), and every
request must carry `Authorization: Bearer <token>`. The token is read from `MONEDB_ADMIN_TOKEN` only, never from a flag,
which would show in the list of processes; the server does not start with `-admin-addr` and no token.

## Replication

A primary and a replica, each with **its own data directory**:

```bash
# primary
./bin/monedb -data ./data-primary -addr 127.0.0.1:5433 -replication-addr 127.0.0.1:5434

# replica: follows the primary, answers SELECT only
./bin/monedb -data ./data-replica -addr 127.0.0.1:5435 -replica-of 127.0.0.1:5434
```

If the primary is lost, send `PROMOTE` to the replica: it stops following, rolls back the
transactions the primary had not finished, and starts accepting writes.

## Architecture

```
cmd/
  monedb/            server
  monesql/           command-line client (like psql)
internal/
  server/            connections, text protocol, primary and replica roles
  sql/lexer/         SQL -> tokens
  sql/parser/        tokens -> AST (recursive descent)
  sql/ast/           AST nodes
  executor/          runs a statement on the tables
  catalog/           table and column metadata, stored in a system table
  row/               row encoding
  types/             SQL types
  storage/page/      8 KiB slotted pages
  storage/disk/      page-level file I/O
  storage/buffer/    buffer pool (cache and eviction)
  storage/heap/      table rows (RID = page, slot)
  txn/               transactions (one per statement)
  wal/               write-ahead log: segments, records, checkpoint control file
  recovery/          checkpoint, crash recovery (redo and undo), continuous replay
  replication/       sending the log to a replica, and following a primary
  health/            liveness and readiness probes
  planner/           placeholder, not implemented yet
  index/btree/       placeholder, not implemented yet
```

## Limitations

This is a learning project, not a production database.

- No indexes and no planner: every query scans the table.
- Each statement is its own transaction: no `BEGIN`/`COMMIT`/`ROLLBACK`, and no MVCC.
- No online rollback: a statement that fails halfway keeps its changes until the next
  start, where recovery undoes them.
- The old segments of the write-ahead log are never removed, so the log only grows.
- **No authentication** on the client port and on the replication port, which streams the whole
  log: they are open to anyone who can reach them. Bind them to a loopback or private address.
  Only the administration API requires a token.

See [docs/ROADMAP.md](docs/ROADMAP.md) for the plan.

## License

[MIT](LICENSE)

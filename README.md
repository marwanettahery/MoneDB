# MoneDB

A relational database management system (DBMS) written in Go, inspired by PostgreSQL.
Educational project: storage engine, SQL parser, planner, executor, transactions, and WAL.

## Quick start

```bash
make build      # compile ./bin/monedb and ./bin/monesql
make run        # start the server on 127.0.0.1:5433
make client     # in another terminal: interactive SQL client
make test       # tests (with -race)
make lint       # golangci-lint
```

```
monedb=> SELECT id, name FROM users WHERE age >= 18;
OK (parsed *ast.SelectStmt, execution not implemented yet)
```

## Architecture

```
cmd/
  monedb/            server (TCP)
  monesql/           CLI client (like psql)
internal/
  server/            connections + protocol (text for now, pgwire later)
  sql/lexer/         SQL -> tokens
  sql/parser/        tokens -> AST (recursive descent)
  sql/ast/           AST nodes
  planner/           AST -> logical/physical plan
  executor/          Volcano operators (SeqScan, Filter, Project, ...)
  catalog/           schema metadata (tables, columns, indexes)
  types/             SQL types
  storage/page/      8 KiB slotted pages
  storage/disk/      page-level file I/O
  storage/buffer/    buffer pool (cache + eviction)
  storage/heap/      table rows (RID = page, slot)
  index/btree/       B+tree index
  txn/               transactions, MVCC, locks
  wal/               write-ahead log + recovery
```

See [docs/ROADMAP.md](docs/ROADMAP.md) for the implementation plan.

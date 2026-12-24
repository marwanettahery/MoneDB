# Roadmap

Each step produces something testable end to end.

- [x] **0. Skeleton**: module, TCP server, CLI client, CI
- [x] **1. Lexer**: SQL tokens, keywords, literals, comments
- [x] **2. Parser**: `SELECT`, `CREATE TABLE`, `INSERT`, `UPDATE`, `DELETE`, `WHERE` with `AND`/`OR`/`NOT` and operator precedence, `ORDER BY`, `LIMIT`/`OFFSET`
- [x] **3. Pages + disk manager**: 8 KiB pages, file read/write
- [x] **4. Buffer pool**: cache of N frames, pin/unpin, eviction, dirty-page flush
- [x] **5. Heap file**: slotted pages, insert/get/delete tuples, sequential scan
- [x] **6. Tuple serialization**: encode rows according to the schema (`INT`, `TEXT`, `BOOLEAN`, NULL bitmap)
- [~] **7. Catalog**: tables and columns persisted in a system table, `CREATE TABLE`; `DROP TABLE` is not a statement yet
- [x] **8. Executor**: scan, filter, projection, insert, update, delete, sort, limit
- [x] **9. Write-ahead log**: checksummed records in segment files, log before pages
- [x] **10. Crash recovery**: ARIES-style analysis, redo and undo with compensation records
- [x] **11. Checkpoints**: taken automatically, recovery starts from the last one
- [x] **12. Physical replication**: the primary streams its durable log, replicas replay it, read-only replicas, promotion
- [ ] **13. Remove the old WAL segments**: only what no checkpoint, open transaction or replica still needs
- [ ] **14. Online rollback**: undo a failed statement at once, not at the next start
- [ ] **15. B+tree index**: `CREATE INDEX`, index scan, primary keys
- [ ] **16. Planner**: choose between a scan and an index, joins (nested loop, hash join)
- [~] **17. Transactions**: one per statement today; `BEGIN`/`COMMIT`/`ROLLBACK` and MVCC (xmin/xmax like PostgreSQL) to do
- [ ] **18. Logical replication**: decode the log into row changes
- [ ] **19. PostgreSQL wire protocol**: connect with `psql` and standard Go/Python drivers
- [ ] **20. Authentication** on the client and replication ports

## References

- CMU 15-445 *Intro to Database Systems* (Andy Pavlo): https://15445.courses.cs.cmu.edu
- *Database Internals*, Alex Petrov (O'Reilly)
- *ARIES: A Transaction Recovery Method*, Mohan et al.
- PostgreSQL source code: `src/backend/storage`, `src/backend/access/heap`, `src/backend/replication`
- *Architecture of a Database System*, Hellerstein, Stonebraker, Hamilton

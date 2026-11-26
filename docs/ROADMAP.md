# Roadmap

Each step produces something testable end to end.

- [x] **0. Skeleton**: module, TCP server, CLI client, CI
- [x] **1. Lexer**: SQL tokens, keywords, literals, comments
- [~] **2. Parser**: `SELECT ... FROM ... WHERE` done; next: `CREATE TABLE`, `INSERT`, `UPDATE`, `DELETE`, `AND/OR`, operator precedence
- [x] **3. Pages + disk manager**: 8 KiB pages, file read/write
- [ ] **4. Buffer pool**: cache of N frames, pin/unpin, LRU/Clock eviction, dirty-page flush
- [ ] **5. Heap file**: slotted pages, insert/get/delete tuples, sequential scan
- [ ] **6. Tuple serialization**: encode rows according to the schema (INT, TEXT, BOOL, NULL bitmap)
- [ ] **7. Catalog**: persist tables and columns; `CREATE TABLE` / `DROP TABLE`
- [ ] **8. Executor (Volcano)**: SeqScan → Filter → Projection → Insert; first real `SELECT`
- [ ] **9. B+tree index**: `CREATE INDEX`, IndexScan, primary keys
- [ ] **10. Planner**: choose SeqScan vs IndexScan, `ORDER BY`, `LIMIT`, joins (nested loop, hash join)
- [ ] **11. WAL + recovery**: log before writing pages, redo/undo after a crash
- [ ] **12. Transactions**: `BEGIN/COMMIT/ROLLBACK`, MVCC (xmin/xmax like PostgreSQL), vacuum
- [ ] **13. PostgreSQL wire protocol**: connect with `psql` and standard Go/Python drivers

## References

- CMU 15-445 *Intro to Database Systems* (Andy Pavlo): https://15445.courses.cs.cmu.edu
- *Database Internals*, Alex Petrov (O'Reilly)
- PostgreSQL source code: `src/backend/storage`, `src/backend/access/heap`
- *Architecture of a Database System*, Hellerstein, Stonebraker, Hamilton

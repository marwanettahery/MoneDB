// Package buffer implements the buffer pool: an in-memory cache of pages with
// pin counts, dirty flags and an LRU eviction policy, built on the disk manager.
//
// # Write-ahead
//
// Once the pool is connected to the write-ahead log (SetLog), it never writes a
// page to disk before the log is durable up to the LSN of the page, which is the
// LSN of the last record that changed it. Every write goes through this rule:
// FlushPage, FlushAll and the eviction of a dirty page. Without it, a crash could
// leave on disk a change whose record was lost, and recovery could not undo it.
package buffer

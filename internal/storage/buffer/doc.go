// Package buffer implements the buffer pool: an in-memory cache of pages with
// pin counts, dirty flags and an LRU eviction policy, built on the disk manager.
package buffer

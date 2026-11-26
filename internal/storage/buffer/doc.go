// Package buffer implements the buffer pool: an in-memory cache of pages
// with pin counts, dirty flags and an eviction policy (LRU / Clock).
// TODO: FetchPage, UnpinPage, NewPage, FlushPage.
package buffer

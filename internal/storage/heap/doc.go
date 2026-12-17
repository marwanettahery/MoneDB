// Package heap stores table rows (tuples) in slotted pages.
// Each row is addressed by a RID = (page ID, slot number).
//
// # Logging
//
// Insert and Delete take a Logger (a transaction). The change is written ahead:
// the record goes to the log first, the page is changed only if that worked, and
// then the page gets the LSN of the record. Adding a page to the file is logged
// too (LinkPage), because a page that is not linked is lost after a crash.
package heap

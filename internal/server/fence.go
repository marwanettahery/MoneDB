package server

// Fence makes the server stop writing, for good: it is what an operator does to a
// primary that it replaces, before it promotes another server, so that the old one
// cannot go on accepting writes if it comes back (it may only be cut off from the
// network, or stuck). Two primaries that write at the same time would give two
// histories that cannot be merged.
//
//   - When Fence returns, no statement that writes is running and none will start:
//     it takes s.mu, which a running statement holds, and it sets the flag under
//     it. A statement that arrives after is refused with "ERROR: fenced: only
//     SELECT is allowed"; a SELECT still runs, and writes nothing in the log.
//   - A fenced server takes no checkpoint (Checkpoint returns ErrFenced, and the
//     loop of the automatic ones skips its ticks) and cannot be promoted (Promote
//     returns ErrFenced): a checkpoint or an undo would write in its log.
//   - It keeps serving its log to the replicas that follow it, and Status says
//     "fenced": true.
//   - It works on any server, a replica included (which cannot write anyway): the
//     mark is what stops it from being promoted. It is idempotent, and it never
//     fails.
//   - There is no way back. A server that must serve again is restarted as a
//     passive one (Config.Passive): after a basculement its log may have parted
//     from the one of the new primary, and only an operator knows if it can follow
//     it.
func (s *Server) Fence() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fenced.Store(true)
	return nil
}

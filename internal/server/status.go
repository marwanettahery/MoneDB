package server

// The roles that a server reports in its Status.
const (
	// RolePrimary is a server that accepts writes.
	RolePrimary = "primary"
	// RoleReplica is a read-only server that follows a primary.
	RoleReplica = "replica"
)

// Status is what a server says about itself: the role it plays and how far its log
// goes. An operator reads it to decide which replica to promote.
type Status struct {
	// Role is RolePrimary or RoleReplica.
	Role string `json:"role"`
	// FlushedLSN is the LSN up to which the log of the server is durable
	// (wal.Log.FlushedLSN). For a replica it is how much of the log of its primary
	// it has received: the most advanced replica is the one with the largest.
	FlushedLSN uint64 `json:"flushedLSN"`
	// Following is the replication address of the primary that a replica follows
	// (Config.ReplicaOf, or the one of the last Follow). It is empty, and left out of
	// the JSON, for a primary and for a replica that follows nobody.
	Following string `json:"following,omitempty"`
	// Fenced is true when the server was fenced (Fence): it refuses every write and
	// cannot be promoted. Left out of the JSON when it is false.
	Fenced bool `json:"fenced,omitempty"`
}

// Status returns the status of the server. It is read at every call, never kept:
//
//   - Role is RoleReplica while the server is a replica (s.replica), RolePrimary
//     otherwise, including a replica that was promoted (Promote);
//   - FlushedLSN is s.log.FlushedLSN();
//   - Following is the primary that the replica follows now (Config.ReplicaOf, or
//     the address of the last Follow), empty for a replica that follows nobody, and
//     empty for a primary, whether it always was one or was promoted (it follows
//     nothing any more);
//   - Fenced is true once Fence was called, whatever the role.
//
// It is safe for concurrent use and does not take s.mu: the status must stay
// readable while a statement runs.
func (s *Server) Status() Status {
	status := Status{FlushedLSN: uint64(s.log.FlushedLSN()), Fenced: s.fenced.Load()}
	if s.replica.Load() {
		status.Role = RoleReplica
		s.followMu.Lock()
		status.Following = s.followAddr
		s.followMu.Unlock()
	} else {
		status.Role = RolePrimary
	}
	return status
}

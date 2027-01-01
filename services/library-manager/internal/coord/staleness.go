package coord

import "os"

// IsStaleHolder reports whether h is definitively dead and may be
// safely overwritten. Call it only while holding the series lock
// (Coordinator.WithSeries). Returns true only when h.Host matches our
// host identity (we never auto-break cross-host claims; the holding
// machine may be partitioned, not crashed) AND either:
//
//   - h.PID is our own. Apply holds the series lock for as long as it
//     holds its claim, so no claim we can read under that lock belongs
//     to a running apply of this process. It was left by an earlier
//     process with the same PID, which is the normal case in a
//     container, where the server is usually PID 1, or by an apply
//     that could not release it.
//   - no process with h.PID exists.
//
// Anything else counts as alive: false negatives just surface a
// BusyError the user can override with `kura reconcile recover
// --force`; false positives would let a peer clobber a live writer's
// state. Two servers that run at the same time with one KURA_HOST_ID
// are not supported: each can take the claim of the other for dead.
func IsStaleHolder(h Holder) bool {
	if h.Host != currentHost() {
		return false
	}
	return h.PID == os.Getpid() || processIsDefinitelyDead(h.PID)
}

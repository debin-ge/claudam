package resources

import "time"

// Host connection states (01 §5.1). They sit beside the host phase, not
// in it, and only affect display and scheduling.
const (
	ConnOnline  = "Online"
	ConnStale   = "Stale"
	ConnOffline = "Offline"
)

// ConnectionState reports a host's connection from the agent's last
// contact: within ConnStaleAfter Online, within ConnOfflineAfter Stale,
// later or never Offline. The control plane records a contact on every
// status long-poll answer (03 §3.1), so a reconnect within seconds never
// shows.
func ConnectionState(lastContact *time.Time, now time.Time) string {
	if lastContact == nil {
		return ConnOffline
	}
	switch age := now.Sub(*lastContact); {
	case age <= ConnStaleAfter:
		return ConnOnline
	case age <= ConnOfflineAfter:
		return ConnStale
	}
	return ConnOffline
}

package httpapi

import (
	"net/http"
	"os"
	"time"

	"github.com/jefffroman/tavernator/internal/version"
)

// Health is the diagnostic payload. It combines build identity (which changes
// only when the binary is replaced) with runtime state (which does not), so an
// operator can tell at a glance which code and which data a client is running.
//
// Later phases extend this with update state: last check, latest seen version,
// probation, and rollback history.
type Health struct {
	version.Info

	DataVersion  string `json:"data_version"`
	Combinations int    `json:"combinations"`

	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
	UptimeSec int64  `json:"uptime_seconds"`
}

func (s *Server) health() Health {
	lists := s.store.Load()
	return Health{
		Info:         version.Get(),
		DataVersion:  lists.Version,
		Combinations: lists.Combinations(),
		PID:          os.Getpid(),
		StartedAt:    s.started.UTC().Format(time.RFC3339),
		UptimeSec:    int64(s.now().Sub(s.started).Seconds()),
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.health())
}

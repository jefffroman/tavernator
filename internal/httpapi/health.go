package httpapi

import (
	"net/http"
	"os"
	"time"

	"github.com/jefffroman/tavernator/internal/probation"
	"github.com/jefffroman/tavernator/internal/updater"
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

	// ListenerInherited reports that this process adopted its socket from a
	// predecessor rather than binding fresh — that is, it arrived by update
	// rather than by launch. ZeroDowntimeRestart reports whether the next
	// restart can do the same. The platform difference is stated here rather
	// than left for someone to discover.
	ListenerInherited   bool `json:"listener_inherited"`
	ZeroDowntimeRestart bool `json:"zero_downtime_restart"`

	// Update is absent when self-update is unavailable — a development build,
	// or one without a trust root compiled in.
	Update *updater.Status `json:"update,omitempty"`

	// Probation explains why a client is running an older version than the feed
	// offers: a version on trial, or one that was rolled back and blacklisted.
	// Without this, a stuck client is indistinguishable from a current one.
	Probation *probation.State `json:"probation,omitempty"`
}

func (s *Server) health() Health {
	lists := s.store.Load()
	h := Health{
		Info:                version.Get(),
		DataVersion:         lists.Version,
		Combinations:        lists.Combinations(),
		PID:                 os.Getpid(),
		StartedAt:           s.started.UTC().Format(time.RFC3339),
		UptimeSec:           int64(s.now().Sub(s.started).Seconds()),
		ListenerInherited:   s.listenerInherited,
		ZeroDowntimeRestart: s.zeroDowntimeRestart,
	}
	if s.updateStatus != nil {
		st := s.updateStatus()
		h.Update = &st
	}
	if s.probationState != nil {
		st := s.probationState()
		h.Probation = &st
	}
	return h
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.health())
}

//go:build integration

package integration

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/probation"
	"github.com/jefffroman/tavernator/internal/version"
)

// The hole nothing else can cover: a successor that dies before it can record
// anything.
//
// The pre-flight self-check passes, because the artifact answers --selfcheck
// correctly. The attempt counter never advances, because the successor never
// runs any of our code. No process is left alive to notice. Only the watchdog —
// spawned from the previous, known-good binary before the swap — can put things
// back.
func TestWatchdogRevertsAnUpdateThatDiesOnStartup(t *testing.T) {
	if runtime := version.Platform(); strings.HasPrefix(runtime, "windows/") {
		t.Skip("the shell-script stand-in for a dying binary is POSIX-only")
	}

	h := newHarness(t)
	h.server.SetNow(serverNow)

	// A short probe timeout keeps the watchdog's derived deadline short.
	h.overrideConfig(map[string]any{"probe_timeout": "2s"})

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)

	// An artifact that passes the pre-flight and then dies. It answers
	// --selfcheck exactly as a real binary would, so nothing before the swap can
	// tell it apart; run for real, it exits immediately.
	dying := filepath.Join(h.dir, "dying")
	writeFile(t, dying, []byte(fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--selfcheck" ]; then
  printf '{"ok":true,"code_version":"%s","platform":"%s","data_schema_min":1,"data_schema_max":1}\n'
  exit 0
fi
exit 1
`, v2, version.Platform())), 0o755)
	h.publish(v2, "2026.07.12.1", dying, nil)

	h.start()
	before := h.waitForHealthy(15 * time.Second)
	if before.Code != v1 {
		t.Fatalf("started as %s, want %s", before.Code, v1)
	}

	h.triggerCheck()

	// The update installs, the process execs into the dying artifact, and
	// nothing is left running. Wait on the blacklist entry: the client is
	// already on v1, so waiting for that version would pass before anything had
	// happened.
	st := h.waitForBlacklist(v2, 90*time.Second)

	if st.Phase != probation.Idle {
		t.Errorf("Phase = %q, want %q after a revert — a restored version must not be on trial",
			st.Phase, probation.Idle)
	}
	if !strings.Contains(h.logs(), "watchdog") {
		t.Error("no watchdog activity in the log; recovery came from somewhere else")
	}

	// And the restored version is serving again.
	got := h.waitForVersion(v1, 30*time.Second)
	if got.Code != v1 {
		t.Fatalf("running %s, want the restored %s", got.Code, v1)
	}
	if got.PID == before.PID {
		t.Error("pid unchanged; the original process was never replaced, " +
			"so this did not exercise the watchdog at all")
	}
}

// A version that dies on startup must eventually stop being retried, or the
// client reinstalls and reverts it forever.
//
// This is the case where the attempt counter cannot help — the successor never
// runs long enough to increment it — so each failure has to count on the way
// out instead.
func TestRepeatedlyDyingUpdateIsEventuallyBlacklisted(t *testing.T) {
	if strings.HasPrefix(version.Platform(), "windows/") {
		t.Skip("the shell-script stand-in for a dying binary is POSIX-only")
	}

	h := newHarness(t)
	h.server.SetNow(serverNow)
	h.overrideConfig(map[string]any{"probe_timeout": "2s", "max_update_attempts": 1})

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)

	dying := filepath.Join(h.dir, "dying")
	writeFile(t, dying, []byte(fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--selfcheck" ]; then
  printf '{"ok":true,"code_version":"%s","platform":"%s","data_schema_min":1,"data_schema_max":1}\n'
  exit 0
fi
exit 1
`, v2, version.Platform())), 0o755)
	h.publish(v2, "2026.07.12.1", dying, nil)

	h.start()
	h.triggerCheck()
	h.waitForBlacklist(v2, 90*time.Second)
	h.waitForVersion(v1, 30*time.Second)

	// One failure is enough with max_update_attempts of 1, so the next check
	// must refuse it rather than trying again.
	decision := h.triggerCheck()
	time.Sleep(2 * time.Second)

	if got := h.waitForHealthy(10 * time.Second); got.Code != v1 {
		t.Fatalf("running %s; the blacklisted version was reinstalled", got.Code)
	}
	if !strings.Contains(decision, "will not be retried") {
		t.Errorf("decision = %q, want it to say the version is blacklisted", decision)
	}
}

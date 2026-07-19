//go:build integration

package integration

import (
	"crypto/ed25519"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/jefffroman/tavernator/internal/release"
)

const (
	v1 = "2026.07.18.1"
	v2 = "2026.07.19.1"
)

// The headline test: a running process replaces itself with a newer version.
//
// Everything real is real here — the binaries are built by the toolchain, the
// manifest is signed with ed25519, it is served over HTTP to the production
// GitHub client, and the production installer performs the swap. If this
// passes, the exercise's central claim holds.
func TestSelfUpdateReplacesTheRunningProcess(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)
	h.publish(v2, "2026.07.12.1", h.build(v2, filepath.Join(h.dir, "v2", "tavernator")), nil)

	h.start()

	before := h.waitForHealthy(15 * time.Second)
	if before.Code != v1 {
		t.Fatalf("started as %s, want %s", before.Code, v1)
	}

	h.triggerCheck()

	after := h.waitForVersion(v2, 30*time.Second)

	// How the process was replaced differs by platform, and the pid is the
	// evidence. POSIX uses execve: same process, same pid, new program, with the
	// listening socket carried across on an inherited descriptor — so a changed
	// pid there would mean the handoff silently fell back to spawn-and-exit.
	// Windows has no execve and must spawn a successor, so its pid necessarily
	// changes.
	if runtime.GOOS == "windows" {
		if after.PID == before.PID {
			t.Errorf("pid unchanged at %d; the process was not replaced", after.PID)
		}
	} else {
		if after.PID != before.PID {
			t.Errorf("pid changed %d -> %d; the socket handoff fell back to spawn-and-exit "+
				"instead of exec'ing in place", before.PID, after.PID)
		}
		if !after.ListenerInherited {
			t.Error("the new version did not inherit its listening socket; " +
				"the port was unbound across the restart")
		}
		if !after.ZeroDowntimeRestart {
			t.Error("zero_downtime_restart is false on a platform that supports the handoff")
		}
	}

	// The previous binary is retained at a fixed path so a rollback never has to
	// go looking for it.
	files := h.installedFiles()
	if !slices.Contains(files, "tavernator.prev") {
		t.Errorf("install dir %v has no retained previous binary", files)
	}

	// And it still does its job.
	if after.Combinations == 0 {
		t.Error("the updated process reports no word list combinations")
	}
}

// A release signed by a key the client does not trust must be refused, and the
// client must keep running the version it has.
func TestUntrustedSignatureIsRefused(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)

	_, rogue, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	h.publishSignedBy(rogue, v2, h.build(v2, filepath.Join(h.dir, "v2", "tavernator")))

	h.start()
	h.triggerCheck()

	// Give it room to do the wrong thing, then confirm it did not.
	time.Sleep(2 * time.Second)

	got := h.waitForHealthy(5 * time.Second)
	if got.Code != v1 {
		t.Fatalf("running %s after an untrusted release; it should have stayed on %s", got.Code, v1)
	}
	if got.Update == nil || got.Update.LastCheckError == "" {
		t.Error("health does not report why the release was rejected")
	}
	if !slices.Contains(h.installedFiles(), "tavernator") {
		t.Error("the installed binary went missing after a rejected update")
	}
}

// An older release must be refused even though its signature is perfectly
// genuine — otherwise replaying an old release reintroduces its bugs.
func TestDowngradeIsRefused(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	installed := filepath.Join(h.install, "tavernator")
	h.build(v2, installed) // running the newer version
	h.publish(v1, "2026.07.12.1", h.build(v1, filepath.Join(h.dir, "v1", "tavernator")), nil)

	h.start()
	decision := h.triggerCheck()

	if got := h.waitForHealthy(5 * time.Second); got.Code != v2 {
		t.Fatalf("running %s after an offered downgrade; it should have stayed on %s", got.Code, v2)
	}
	if decision == "" {
		t.Error("no decision reported for the refused downgrade")
	}
}

// A release dated in the future is held until its date arrives, so a rollout
// can be timed to an announcement.
func TestStagedReleaseIsHeldUntilItsDate(t *testing.T) {
	h := newHarness(t)
	// The server's clock is the authority, and it says the release is not due.
	h.server.SetNow(time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC))

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)
	future := h.build(v2, filepath.Join(h.dir, "v2", "tavernator"))
	h.publish(v2, "2026.07.12.1", future, func(m *release.Manifest) {
		m.ReleasedAt = time.Date(2026, 7, 19, 0, 0, 0, 0, time.UTC)
	})

	h.start()
	h.triggerCheck()
	time.Sleep(2 * time.Second)

	if got := h.waitForHealthy(5 * time.Second); got.Code != v1 {
		t.Fatalf("installed a staged release early: running %s, want %s", got.Code, v1)
	}

	// Advance the *server's* clock. Nothing about the client changes.
	h.server.SetNow(time.Date(2026, 7, 19, 6, 0, 0, 0, time.UTC))
	h.triggerCheck()

	if got := h.waitForVersion(v2, 30*time.Second); got.Code != v2 {
		t.Fatalf("release was not applied once its date arrived: running %s", got.Code)
	}
}

// GitHub's "latest" release is the most recently created one, not the highest
// version — so a hotfix published after a staged release hides it entirely, and
// the staged release would never install. Listing all releases and applying our
// own ordering is what keeps both visible.
//
// This is the scenario that motivated moving off /releases/latest, exercised
// here with real binaries rather than only in unit tests.
func TestHotfixPublishedAfterAStagedReleaseStillInstalls(t *testing.T) {
	h := newHarness(t)

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)

	// Published in the order that breaks "latest": the staged release is created
	// first, then the hotfix.
	staged := h.stage("2026.08.01.1", h.build("2026.08.01.1", filepath.Join(h.dir, "staged", "tavernator")), nil)
	hotfix := h.stage(v2, h.build(v2, filepath.Join(h.dir, "hotfix", "tavernator")), nil)
	h.server.SetReleases(staged, hotfix)

	// A day on which the hotfix is due and the staged release is not.
	h.server.SetNow(time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC))

	h.start()
	h.triggerCheck()

	got := h.waitForVersion(v2, 30*time.Second)
	if got.Code != v2 {
		t.Fatalf("running %s, want the hotfix %s", got.Code, v2)
	}
}

// A binary that cannot report itself healthy must never be swapped in. The
// pre-flight runs it while the working version is still installed, so the cost
// of a bad release is a rejected update rather than a client that no longer
// runs.
func TestBrokenBinaryFailsPreflightAndIsNotInstalled(t *testing.T) {
	h := newHarness(t)
	h.server.SetNow(serverNow)

	installed := filepath.Join(h.install, "tavernator")
	h.build(v1, installed)

	// A "binary" that is not one. It hashes correctly and its manifest is
	// validly signed — only actually running it reveals the problem.
	broken := filepath.Join(h.dir, "broken")
	writeFile(t, broken, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	h.publish(v2, "2026.07.12.1", broken, nil)

	h.start()
	h.triggerCheck()
	time.Sleep(3 * time.Second)

	got := h.waitForHealthy(5 * time.Second)
	if got.Code != v1 {
		t.Fatalf("running %s after a broken release; it should have stayed on %s", got.Code, v1)
	}
	if got.Update == nil || got.Update.LastUpdateError == "" {
		t.Error("health does not report why the update failed")
	}
}

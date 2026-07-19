package probation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jefffroman/tavernator/internal/clock"
)

// Prober decides whether a version on probation is actually working.
//
// It proves the thing that matters — that the process serves traffic — by going
// out through the network stack rather than calling a function. A version can
// start, bind, and still be unable to answer a request; only a real request
// distinguishes those.
//
// It reports the verdict and does nothing about it. Rolling back means touching
// the installation and replacing the process, which belongs to whoever owns
// those, not to the thing measuring health.
type Prober struct {
	Addr    string
	Version string
	Timeout time.Duration
	Clock   clock.Clock
	Log     *slog.Logger

	// Interval between probes. Zero uses a sensible default.
	Interval time.Duration
}

const (
	defaultProbeInterval = 250 * time.Millisecond
	probeRequestTimeout  = 2 * time.Second
)

// Run probes until the version answers correctly or the deadline passes.
//
// It returns nil when the version proved itself, and an error describing what
// was wrong when it did not.
func (p *Prober) Run(ctx context.Context) error {
	interval := p.Interval
	if interval <= 0 {
		interval = defaultProbeInterval
	}
	clk := p.Clock
	if clk == nil {
		clk = clock.Real{}
	}

	deadline := clk.Now().Add(p.Timeout)
	var lastErr error

	for {
		if err := p.probe(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}

		if !clk.Now().Before(deadline) {
			return fmt.Errorf("version %s did not become healthy within %s: %w", p.Version, p.Timeout, lastErr)
		}
		if err := clk.Sleep(ctx, interval); err != nil {
			return err
		}
	}
}

// probe makes one round of real requests.
func (p *Prober) probe(ctx context.Context) error {
	// Identity: is the process serving, and is it the version we installed? A
	// predecessor still holding the port would answer happily otherwise.
	var health struct {
		Code         string `json:"code_version"`
		Combinations int    `json:"combinations"`
	}
	if err := p.getJSON(ctx, "/health", &health); err != nil {
		return err
	}
	if health.Code != p.Version {
		return fmt.Errorf("serving version %s, expected %s", health.Code, p.Version)
	}

	// Function: can it actually do its job? A binary whose word lists failed to
	// load would pass every check above and still be useless.
	var name struct {
		Name string `json:"name"`
	}
	if err := p.getJSON(ctx, "/name", &name); err != nil {
		return err
	}
	if name.Name == "" {
		return fmt.Errorf("generated an empty name")
	}
	return nil
}

func (p *Prober) getJSON(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, probeRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+p.Addr+path, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("probe %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("probe %s: status %s", path, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("probe %s: %w", path, err)
	}
	return nil
}

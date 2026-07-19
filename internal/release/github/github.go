// Package github reads releases from the GitHub Releases API.
//
// GitHub is the whole server component: releases, artifact hosting, and the
// signing pipeline all live there, so the client needs nothing bespoke to talk
// to. The API host and repository are configurable, so a fork can point its
// fleet elsewhere without a code change.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jefffroman/tavernator/internal/release"
	"github.com/jefffroman/tavernator/internal/verify"
)

// Asset names the release pipeline is expected to publish.
const (
	ManifestAsset  = "manifest.json"
	SignatureAsset = "manifest.json.sig"
)

// maxManifestBytes bounds how much is read into memory for the manifest and its
// signature. These are small documents; a release host that serves something
// enormous is malfunctioning or hostile, and either way should not be able to
// exhaust a client's memory.
const maxManifestBytes = 1 << 20 // 1 MiB

// Options configures a Source.
type Options struct {
	// BaseURL is the API root, e.g. https://api.github.com.
	BaseURL string
	// Repo is "owner/name".
	Repo string
	// HTTPClient is optional; a sensible default is used if nil.
	HTTPClient *http.Client
	// UserAgent identifies the client. GitHub requires one.
	UserAgent string
}

// Source reads releases from GitHub.
type Source struct {
	client    *http.Client
	baseURL   string
	owner     string
	repo      string
	userAgent string
}

// New returns a Source for the given repository.
func New(opts Options) (*Source, error) {
	owner, name, ok := strings.Cut(opts.Repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("repo %q must be owner/name", opts.Repo)
	}
	if _, err := url.Parse(opts.BaseURL); err != nil {
		return nil, fmt.Errorf("base url %q: %w", opts.BaseURL, err)
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 60 * time.Second,
			// Asset downloads redirect to a separate storage host. Following
			// them is required; Go's client already drops Authorization on a
			// cross-host hop, and this client sends no credentials regardless.
			// The cap is only to stop a redirect loop.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				return nil
			},
		}
	}

	ua := opts.UserAgent
	if ua == "" {
		ua = "tavernator"
	}

	return &Source{
		client:    client,
		baseURL:   strings.TrimSuffix(opts.BaseURL, "/"),
		owner:     owner,
		repo:      name,
		userAgent: ua,
	}, nil
}

func (s *Source) String() string { return "github:" + s.owner + "/" + s.repo }

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type ghRelease struct {
	TagName    string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []ghAsset `json:"assets"`
}

// Latest fetches the newest published release and its signed manifest.
func (s *Source) Latest(ctx context.Context, q release.Query) (release.Snapshot, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/releases/latest", s.baseURL, s.owner, s.repo)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return release.Snapshot{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", s.userAgent)
	if q.ETag != "" {
		req.Header.Set("If-None-Match", q.ETag)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return release.Snapshot{}, fmt.Errorf("query %s: %w", s, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}()

	// The Date header is required, not best-effort. It is the authority for
	// release embargo, and the alternative — silently falling back to the local
	// clock — is the exact failure this design exists to prevent. Failing closed
	// means a client behind a proxy that strips Date does not update, which is
	// recoverable; installing an embargoed release early is not.
	serverTime, err := parseDate(resp.Header.Get("Date"))
	if err != nil {
		return release.Snapshot{}, err
	}

	switch resp.StatusCode {
	case http.StatusNotModified:
		return release.Snapshot{
			NotModified: true,
			ETag:        q.ETag,
			ServerTime:  serverTime,
		}, nil
	case http.StatusOK:
	case http.StatusNotFound:
		return release.Snapshot{ServerTime: serverTime}, release.ErrNoRelease
	case http.StatusForbidden, http.StatusTooManyRequests:
		return release.Snapshot{}, rateLimitError(resp)
	default:
		return release.Snapshot{}, fmt.Errorf("query %s: unexpected status %s", s, resp.Status)
	}

	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxManifestBytes)).Decode(&rel); err != nil {
		return release.Snapshot{}, fmt.Errorf("decode release from %s: %w", s, err)
	}
	// /releases/latest already excludes these, but a fork could point at an
	// endpoint that does not.
	if rel.Draft || rel.Prerelease {
		return release.Snapshot{ServerTime: serverTime}, release.ErrNoRelease
	}

	manifestAsset, ok := findAsset(rel.Assets, ManifestAsset)
	if !ok {
		return release.Snapshot{}, fmt.Errorf("release %s has no %s asset", rel.TagName, ManifestAsset)
	}
	sigAsset, ok := findAsset(rel.Assets, SignatureAsset)
	if !ok {
		return release.Snapshot{}, fmt.Errorf("release %s has no %s asset", rel.TagName, SignatureAsset)
	}

	raw, err := s.download(ctx, manifestAsset.URL, maxManifestBytes)
	if err != nil {
		return release.Snapshot{}, fmt.Errorf("fetch %s: %w", ManifestAsset, err)
	}
	sigRaw, err := s.download(ctx, sigAsset.URL, maxManifestBytes)
	if err != nil {
		return release.Snapshot{}, fmt.Errorf("fetch %s: %w", SignatureAsset, err)
	}
	sig, err := verify.DecodeSignature(sigRaw)
	if err != nil {
		return release.Snapshot{}, err
	}

	return release.Snapshot{
		ETag:       resp.Header.Get("ETag"),
		ServerTime: serverTime,
		Raw:        raw,
		Signature:  sig,
		Tag:        rel.TagName,
	}, nil
}

// Fetch opens an artifact for streaming.
func (s *Source) Fetch(ctx context.Context, a release.Artifact) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", s.userAgent)
	req.Header.Set("Accept", "application/octet-stream")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", a.Name, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("fetch %s: unexpected status %s", a.Name, resp.Status)
	}

	// Bound the read at the size the signed manifest declares. A server sending
	// more is truncated and a server sending less comes up short — either way
	// the digest will not match and the artifact is rejected. This turns an
	// unbounded write to the client's disk into a bounded one.
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, a.Size), resp.Body}, nil
}

func (s *Source) download(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", s.userAgent)
	req.Header.Set("Accept", "application/octet-stream")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func findAsset(assets []ghAsset, name string) (ghAsset, bool) {
	for _, a := range assets {
		if a.Name == name {
			return a, true
		}
	}
	return ghAsset{}, false
}

func parseDate(h string) (time.Time, error) {
	if h == "" {
		return time.Time{}, errors.New("release server sent no Date header; " +
			"refusing to fall back to the local clock for release eligibility")
	}
	t, err := http.ParseTime(h)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse server Date %q: %w", h, err)
	}
	return t.UTC(), nil
}

// rateLimitError turns GitHub's 403/429 into something that says what to do.
// Unauthenticated clients get 60 requests per hour per IP, which the jittered
// poll interval and conditional requests are designed to stay well inside.
func rateLimitError(resp *http.Response) error {
	if remaining := resp.Header.Get("X-RateLimit-Remaining"); remaining == "0" {
		reset := resp.Header.Get("X-RateLimit-Reset")
		return fmt.Errorf("rate limited by github (limit resets at unix %s); "+
			"increase check_interval or reduce fleet polling", reset)
	}
	return fmt.Errorf("github refused the request: %s", resp.Status)
}

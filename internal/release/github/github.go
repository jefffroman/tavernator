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

// maxManifestBytes bounds how much is read into memory for a manifest, its
// signature, or the feed listing. These are small documents; a release host
// serving something enormous is malfunctioning or hostile, and either way
// should not be able to exhaust a client's memory.
const maxManifestBytes = 1 << 20 // 1 MiB

// perPage is the listing page size.
//
// Only the first page is read. The feed is sorted newest-first, so this bounds
// how many releases can be published during an embargo before an older staged
// release falls off the end and stops being discoverable. 100 is GitHub's
// maximum and is a great many releases for that window.
const perPage = 100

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

// List reads the release feed.
//
// It deliberately lists rather than asking for the latest release. GitHub's
// "latest" is the most recently created release, not the highest version — so a
// release staged for a future date is hidden the moment any hotfix is published
// after it, and would then never install. Listing lets the client apply its own
// ordering and its own notion of eligibility.
func (s *Source) List(ctx context.Context, q release.Query) (release.Listing, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/%s/releases?per_page=%d", s.baseURL, s.owner, s.repo, perPage)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return release.Listing{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", s.userAgent)
	if q.ETag != "" {
		req.Header.Set("If-None-Match", q.ETag)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return release.Listing{}, fmt.Errorf("query %s: %w", s, err)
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
		return release.Listing{}, err
	}

	switch resp.StatusCode {
	case http.StatusNotModified:
		return release.Listing{NotModified: true, ETag: q.ETag, ServerTime: serverTime}, nil
	case http.StatusOK:
	case http.StatusNotFound:
		return release.Listing{ServerTime: serverTime}, release.ErrNoRelease
	case http.StatusForbidden, http.StatusTooManyRequests:
		return release.Listing{}, rateLimitError(resp)
	default:
		return release.Listing{}, fmt.Errorf("query %s: unexpected status %s", s, resp.Status)
	}

	var raw []ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxManifestBytes)).Decode(&raw); err != nil {
		return release.Listing{}, fmt.Errorf("decode releases from %s: %w", s, err)
	}

	listing := release.Listing{ETag: resp.Header.Get("ETag"), ServerTime: serverTime}
	for _, r := range raw {
		ref, ok := toRef(r)
		if !ok {
			// Not one of ours: a draft, a prerelease, a tag that is not CalVer,
			// or a release without a signed manifest. Skipping is correct and
			// unremarkable — a repository may hold releases this scheme did not
			// produce.
			continue
		}
		listing.Releases = append(listing.Releases, ref)
	}
	return listing, nil
}

func toRef(r ghRelease) (release.Ref, bool) {
	if r.Draft || r.Prerelease {
		return release.Ref{}, false
	}
	v, err := release.ParseVersion(strings.TrimPrefix(r.TagName, "v"))
	if err != nil {
		return release.Ref{}, false
	}
	manifest, ok := findAsset(r.Assets, ManifestAsset)
	if !ok {
		return release.Ref{}, false
	}
	sig, ok := findAsset(r.Assets, SignatureAsset)
	if !ok {
		return release.Ref{}, false
	}
	return release.Ref{
		Tag:          r.TagName,
		Version:      v,
		ManifestURL:  manifest.URL,
		SignatureURL: sig.URL,
	}, true
}

// Manifest fetches one release's signed manifest.
func (s *Source) Manifest(ctx context.Context, ref release.Ref) (release.Signed, error) {
	raw, err := s.download(ctx, ref.ManifestURL, maxManifestBytes)
	if err != nil {
		return release.Signed{}, fmt.Errorf("fetch %s for %s: %w", ManifestAsset, ref.Tag, err)
	}
	sigRaw, err := s.download(ctx, ref.SignatureURL, maxManifestBytes)
	if err != nil {
		return release.Signed{}, fmt.Errorf("fetch %s for %s: %w", SignatureAsset, ref.Tag, err)
	}
	sig, err := verify.DecodeSignature(sigRaw)
	if err != nil {
		return release.Signed{}, err
	}
	return release.Signed{Raw: raw, Sig: sig}, nil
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

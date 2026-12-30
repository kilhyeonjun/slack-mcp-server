package transport

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"
)

var (
	ErrUnauthenticated = errors.New("authentication rejected")
	ErrFileDenied      = errors.New("file not available")
)

// Set only before creating the dedicated worker's provider.
var originalDeadline time.Time

// RestrictOriginalProcess confines the single-use worker's SDK to its request deadline.
func RestrictOriginalProcess(ctx context.Context) {
	originalDeadline, _ = ctx.Deadline()
}

func workerTransport(base http.RoundTripper) http.RoundTripper {
	if originalDeadline.IsZero() {
		return base
	}
	return originalGuard{base}
}

type originalKey struct{}
type originalSpec struct {
	size  int64
	media string
}

// WithOriginal applies only to the single SDK download, not ordinary MCP requests.
func WithOriginal(ctx context.Context, size int, media string) context.Context {
	return context.WithValue(ctx, originalKey{}, originalSpec{int64(size), media})
}

type originalGuard struct{ http.RoundTripper }

func (g originalGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	spec, strict := req.Context().Value(originalKey{}).(originalSpec)
	if !strict {
		host := req.URL.Host
		if req.URL.Scheme != "https" || req.URL.User != nil ||
			(host != "slack.com" && !strings.HasSuffix(host, ".slack.com")) ||
			(req.URL.Path != "/api/auth.test" && req.URL.Path != "/api/files.info") {
			return nil, errors.New("unsupported Slack API location")
		}
		resp, err := g.RoundTripper.RoundTrip(req)
		if err == nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
			resp.Body.Close()
			return nil, errors.New("unexpected Slack API redirect")
		}
		return resp, err
	}
	if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "files.slack.com" || req.URL.User != nil {
		return nil, errors.New("unsupported original location")
	}
	req = req.Clone(req.Context())
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := g.RoundTripper.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// Reject redirects here, before net/http can follow them.
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		resp.Body.Close()
		return nil, ErrUnauthenticated
	case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		resp.Body.Close()
		return nil, ErrFileDenied
	}
	encoding := resp.Header.Values("Content-Encoding")
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	// Why: Slack can serve url_private_download as force-download instead of the file's own type.
	generic := media == "application/octet-stream" || media == "application/force-download"
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Range") != "" ||
		resp.Uncompressed || len(encoding) > 1 || (len(encoding) == 1 && !strings.EqualFold(encoding[0], "identity")) ||
		(resp.ContentLength >= 0 && resp.ContentLength != spec.size) || len(resp.Header.Values("Content-Type")) != 1 ||
		err != nil || media == "text/html" || media == "application/xhtml+xml" ||
		(media != spec.media && !generic) {
		resp.Body.Close()
		return nil, errors.New("invalid original response")
	}
	return resp, nil
}

func workerTimeout() time.Duration {
	if originalDeadline.IsZero() {
		return 30 * time.Second
	}
	return max(time.Millisecond, min(30*time.Second, time.Until(originalDeadline)))
}

package transport

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type originalRoundTrip func(*http.Request) (*http.Response, error)

func (f originalRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOriginalResponseUnit(t *testing.T) {
	for _, tc := range []struct {
		name           string
		status         int
		media          string
		size           int64
		strict, accept bool
	}{
		{"original", 200, "image/png", 4, true, true},
		{"binary", 200, "application/octet-stream", -1, true, true},
		{"force download", 200, "application/force-download", 4, true, true},
		{"force download size", 200, "application/force-download", 6, true, false},
		{"redirect", 302, "image/png", 4, true, false},
		{"forbidden", 403, "image/png", 4, true, false},
		{"html", 200, "text/html; charset=utf-8", 4, true, false},
		{"partial", 206, "image/png", 4, true, false},
		{"size", 200, "image/png", 6, true, false},
		{"encoded", 200, "image/png", 4, true, false},
		{"encoded twice", 200, "image/png", 4, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := http.Client{Transport: originalGuard{originalRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				h := make(http.Header)
				h.Set("Content-Type", tc.media)
				h.Set("Location", "https://example.invalid/other")
				if r.Header.Get("Accept-Encoding") != "identity" {
					t.Error("missing identity request")
				}
				if tc.name == "encoded" {
					h.Set("Content-Encoding", "br")
				}
				if tc.name == "encoded twice" {
					h["Content-Encoding"] = []string{"identity", "gzip"}
				}
				return &http.Response{Request: r, StatusCode: tc.status, Header: h, ContentLength: tc.size, Body: io.NopCloser(strings.NewReader("test"))}, nil
			})}}
			ctx := context.Background()
			if tc.strict {
				ctx = WithOriginal(ctx, 4, "image/png")
			}
			req, err := http.NewRequestWithContext(ctx, "GET", "https://files.slack.com/fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := client.Do(req)
			if res != nil {
				res.Body.Close()
			}
			if (err == nil) != tc.accept || calls != 1 {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
		})
	}
}

func TestOriginalAPIUnit(t *testing.T) {
	for _, endpoint := range []string{"https://slack.com/api/auth.test", "https://team.slack.com/api/files.info", "https://slack.com.example/api/files.info"} {
		calls := 0
		base := originalRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{Request: r, StatusCode: 307, Header: http.Header{"Location": {"https://example.invalid/other"}}, Body: http.NoBody}, nil
		})
		req, err := http.NewRequest("POST", endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (originalGuard{base}).RoundTrip(req); err == nil {
			t.Fatal("accepted redirect")
		}
		if strings.Contains(endpoint, ".example") && calls != 0 {
			t.Fatal("unexpected API host reached transport")
		}
		if !strings.Contains(endpoint, ".example") && calls != 1 {
			t.Fatal("expected API host rejected")
		}
		resp, err := workerTransport(base).RoundTrip(req)
		if err != nil || resp.StatusCode != 307 {
			t.Fatal("ordinary MCP behavior changed")
		}
	}
}

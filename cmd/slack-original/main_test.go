package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/korotovsky/slack-mcp-server/pkg/transport"
	"github.com/slack-go/slack"
)

const sampleRequest = `{"profile":"gd","team_id":"T1","user_id":"U1","file_id":"F123456"}`

type fixture struct {
	me                   slack.AuthTestResponse
	file                 slack.File
	infoErr, downloadErr error
	body                 []byte
	urls                 []string
	lookups              int
}

func (f *fixture) AuthTest() (*slack.AuthTestResponse, error) { return &f.me, nil }
func (f *fixture) GetFileInfoContext(context.Context, string, int, int) (*slack.File, []slack.Comment, *slack.Paging, error) {
	f.lookups++
	return &f.file, nil, nil, f.infoErr
}
func (f *fixture) GetFileContext(_ context.Context, target string, dst io.Writer) error {
	f.urls = append(f.urls, target)
	if _, err := dst.Write(f.body); err != nil {
		return err
	}
	return f.downloadErr
}
func sample() *fixture {
	return &fixture{me: slack.AuthTestResponse{TeamID: "T1", UserID: "U1"}, file: slack.File{ID: "F123456", Name: "a.bin", Mode: "hosted", Size: 4, Mimetype: "application/octet-stream", URLPrivateDownload: "https://files.slack.com/original", URLPrivate: "https://files.slack.com/alt", Thumb1024: "https://files.slack.com/thumb"}, body: []byte{0, 10, 13, 255}}
}
func invoke(t *testing.T, f *fixture, req string) ([]byte, string) {
	t.Helper()
	var output bytes.Buffer
	if err := serve(context.Background(), strings.NewReader(req), &output, "gd", func(string) (reader, string) { return f, "" }); err != nil {
		t.Fatal(err)
	}
	h, body, ok := bytes.Cut(output.Bytes(), []byte("\n"))
	var head struct {
		Error    string
		Original bool
		Size     int
		Request  request
	}
	if !ok || json.Unmarshal(h, &head) != nil {
		t.Fatalf("bad header %q", h)
	}
	if head.Error == "" && (!head.Original || head.Size != len(body) || head.Request.File != "F123456" || head.Request.Team != "T1" || head.Request.User != "U1") {
		t.Fatalf("unexpected original receipt %q", h)
	}
	return body, head.Error
}
func TestOriginalUnit(t *testing.T) {
	f := sample()
	b, code := invoke(t, f, sampleRequest)
	if code != "" || !bytes.Equal(b, f.body) || len(f.urls) != 1 || f.urls[0] != f.file.URLPrivateDownload {
		t.Fatalf("%q %q %v", code, b, f.urls)
	}
	for _, req := range []string{strings.Replace(sampleRequest, "gd", "kh", 1), strings.Replace(sampleRequest, "gd", "gp", 1), strings.Replace(sampleRequest, "F123456", "F123456/..", 1), sampleRequest + `{}`, strings.TrimSuffix(sampleRequest, "}") + `,"url":"other"}`, strings.Repeat(" ", 1025) + sampleRequest} {
		if err := serve(context.Background(), strings.NewReader(req), io.Discard, "gd", func(string) (reader, string) { t.Fatal("opened provider for invalid request"); return nil, "" }); err != nil {
			t.Fatal(err)
		}
	}
}
func TestPrivateOriginalBytesUnit(t *testing.T) {
	for _, tc := range []struct {
		mode, name, media string
		data              string
	}{
		{"snippet", "sample.py", "text/plain; charset=utf-8", "\xef\xbb\xbf# π\r\nprint(1)\r\n"},
		{"snippet", "script", "text/x-python", "print('no final newline')"},
		{"post", "note", "application/vnd.slack-docs", "{\"text\":\"line\\n\"}\n"},
		{"hosted", "photo.png", "image/png", "\x89PNG\r\n\x1a\n\x00\xff"},
		{"hosted", "report.pdf", "application/pdf", "%PDF-1.7\n\x00\xff\n%%EOF"},
		{"hosted", "archive.zip", "application/zip", "PK\x03\x04\x00\xff\r\n"},
	} {
		for _, download := range []bool{true, false} {
			t.Run(tc.mode+"/"+tc.name, func(t *testing.T) {
				f := sample()
				f.file.Mode, f.file.Name, f.file.Mimetype = tc.mode, tc.name, tc.media
				f.file.Editable = tc.mode != "hosted"
				f.file.Size, f.body = len(tc.data), []byte(tc.data)
				want := f.file.URLPrivateDownload
				if !download {
					f.file.URLPrivateDownload = ""
					want = f.file.URLPrivate
				}
				body, code := invoke(t, f, sampleRequest)
				if code != "" || len(f.urls) != 1 || f.urls[0] != want || !bytes.Equal(body, f.body) {
					t.Fatalf("code=%s bytes=%x calls=%v", code, body, f.urls)
				}
			})
		}
	}
}

func TestOriginalRefusalUnit(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		calls      int
		change     func(*fixture)
	}{
		{"team", "identity_mismatch", 0, func(f *fixture) { f.me.TeamID = "T2" }},
		{"user", "identity_mismatch", 0, func(f *fixture) { f.me.UserID = "U2" }},
		{"bot", "identity_mismatch", 0, func(f *fixture) { f.me.BotID = "B1" }},
		{"expired", "auth_failed", 0, func(f *fixture) { f.infoErr = errors.New("invalid_auth") }},
		{"scope", "scope_denied", 0, func(f *fixture) { f.infoErr = errors.New("missing_scope") }},
		{"deleted", "file_denied", 0, func(f *fixture) { f.infoErr = errors.New("file_not_found") }},
		{"unknown", "slack_error", 0, func(f *fixture) { f.infoErr = errors.New("private error") }},
		{"wrong id", "invalid_metadata", 0, func(f *fixture) { f.file.ID = "F123457" }},
		{"deleted mode", "file_denied", 0, func(f *fixture) { f.file.Mode = "tombstone" }},
		{"hidden", "file_denied", 0, func(f *fixture) { f.file.Mode = "hidden_by_limit" }},
		{"external", "external_file", 0, func(f *fixture) { f.file.IsExternal = true }},
		{"remote snippet", "external_file", 0, func(f *fixture) { f.file.Mode = "snippet"; f.file.IsExternal = true }},
		{"remote post", "external_file", 0, func(f *fixture) { f.file.Mode = "post"; f.file.ExternalType = "gdrive" }},
		{"external mode", "external_file", 0, func(f *fixture) { f.file.Mode = "external" }},
		{"unknown mode", "file_unsupported", 0, func(f *fixture) { f.file.Mode = "unknown" }},
		{"no size", "invalid_metadata", 0, func(f *fixture) { f.file.Size = 0 }},
		{"bad mime", "invalid_metadata", 0, func(f *fixture) { f.file.Mimetype = "invalid" }},
		{"html", "file_unsupported", 0, func(f *fixture) { f.file.Mimetype = "text/html" }},
		{"wrong host", "invalid_metadata", 0, func(f *fixture) { f.file.URLPrivateDownload = "https://files.slack.com.example/x" }},
		{"userinfo", "invalid_metadata", 0, func(f *fixture) { f.file.URLPrivateDownload = "https://other@files.slack.com/x" }},
		{"http", "invalid_metadata", 0, func(f *fixture) { f.file.URLPrivateDownload = "http://files.slack.com/x" }},
		{"thumb only", "original_unavailable", 0, func(f *fixture) { f.file.URLPrivateDownload = ""; f.file.URLPrivate = "" }},
		{"snippet denied", "file_denied", 1, func(f *fixture) { f.file.Mode = "snippet"; f.downloadErr = transport.ErrFileDenied }},
		{"limit", "file_too_large", 0, func(f *fixture) { f.file.Size = maxBytes + 1 }},
		{"empty", "invalid_download", 1, func(f *fixture) { f.body = nil }},
		{"truncated", "invalid_download", 1, func(f *fixture) { f.body = f.body[:3] }},
		{"extra", "invalid_download", 1, func(f *fixture) { f.body = append(f.body, 0) }},
		{"late failure", "invalid_download", 1, func(f *fixture) { f.downloadErr = errors.New("access denied") }},
		{"unauthorized download", "auth_failed", 1, func(f *fixture) { f.downloadErr = transport.ErrUnauthenticated }},
		{"deleted during download", "file_denied", 1, func(f *fixture) { f.downloadErr = transport.ErrFileDenied }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sample()
			tc.change(f)
			body, code := invoke(t, f, sampleRequest)
			if len(body) != 0 || code != tc.want || len(f.urls) != tc.calls || (code == "identity_mismatch" && f.lookups != 0) {
				t.Fatalf("code=%s bytes=%d calls=%v lookups=%d", code, len(body), f.urls, f.lookups)
			}
		})
	}
}

func TestOriginalConnectionUnit(t *testing.T) {
	for _, key := range []string{"SLACK_MCP_XOXP_TOKEN", "SLACK_MCP_XOXB_TOKEN", "SLACK_MCP_XOXC_TOKEN", "SLACK_MCP_XOXD_TOKEN"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SLACK_MCP_CUSTOM_TLS", "")
	t.Setenv("SLACK_MCP_SERVER_CA_INSECURE", "")
	check := func(want string) {
		t.Helper()
		var output bytes.Buffer
		if err := serve(context.Background(), strings.NewReader(sampleRequest), &output, "gd", connect); err != nil {
			t.Fatal(err)
		}
		if output.String() != `{"error":"`+want+`"}`+"\n" {
			t.Fatalf("want %s, got %s", want, output.String())
		}
	}
	t.Setenv("SLACK_MCP_CONNECTION_PROFILE", "gp")
	check("identity_mismatch")
	t.Setenv("SLACK_MCP_CONNECTION_PROFILE", "gd")
	check("connection_missing")
	t.Setenv("SLACK_MCP_XOXP_TOKEN", "")
	check("connection_missing")
	t.Setenv("SLACK_MCP_XOXC_TOKEN", "fixture")
	check("connection_missing")
	t.Setenv("SLACK_MCP_XOXC_TOKEN", "")
	t.Setenv("SLACK_MCP_XOXD_TOKEN", "fixture")
	check("connection_missing")
	t.Setenv("SLACK_MCP_XOXP_TOKEN", "fixture")
	t.Setenv("SLACK_MCP_CONNECTION_PROFILE", "")
	check("identity_mismatch")
	t.Setenv("SLACK_MCP_CONNECTION_PROFILE", "gd")
	t.Setenv("SLACK_MCP_CUSTOM_TLS", "1")
	check("transport_error")
	t.Setenv("SLACK_MCP_CUSTOM_TLS", "")
	t.Setenv("SLACK_MCP_SERVER_CA_INSECURE", "1")
	check("transport_error")
}

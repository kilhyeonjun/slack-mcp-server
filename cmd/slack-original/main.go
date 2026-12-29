// A file-only worker for the device MCP. The fork owns its local connection;
// the caller supplies neither credentials nor a download location.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/korotovsky/slack-mcp-server/pkg/transport"
	"github.com/slack-go/slack"
)

const maxBytes = 20 << 20

type request struct {
	Profile string `json:"profile"`
	Team    string `json:"team_id"`
	User    string `json:"user_id"`
	File    string `json:"file_id"`
}

type reader interface {
	AuthTest() (*slack.AuthTestResponse, error)
	GetFileInfoContext(context.Context, string, int, int) (*slack.File, []slack.Comment, *slack.Paging, error)
	GetFileContext(context.Context, string, io.Writer) error
}

var fileID = regexp.MustCompile(`^F[A-Z0-9]{6,20}$`)
var teamID = regexp.MustCompile(`^T[A-Z0-9]{1,31}$`)
var userID = regexp.MustCompile(`^[UW][A-Z0-9]{1,31}$`)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 36*time.Second)
	defer cancel()
	transport.RestrictOriginalProcess(ctx)
	if err := serve(ctx, os.Stdin, os.Stdout, os.Getenv("HARNESS_PROFILE"), connect); err != nil {
		os.Exit(1)
	}
}

func serve(ctx context.Context, in io.Reader, out io.Writer, profile string, open func(string) (reader, string)) error {
	enc := json.NewEncoder(out)
	fail := func(code string) error { return enc.Encode(map[string]string{"error": code}) }
	var q request
	raw, err := io.ReadAll(io.LimitReader(in, 1025))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || len(raw) > 1024 || dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF || !fileID.MatchString(q.File) {
		return fail("invalid_file_id")
	}
	if q.Profile != profile || (profile != "gp" && profile != "gd") {
		return fail("invalid_profile")
	}
	if !teamID.MatchString(q.Team) || !userID.MatchString(q.User) {
		return fail("identity_mismatch")
	}
	api, failure := open(profile)
	if failure != "" {
		return fail(failure)
	}
	me, err := api.AuthTest()
	if err != nil || me == nil {
		return fail("auth_failed")
	}
	if me.TeamID != q.Team || me.UserID != q.User || me.BotID != "" {
		return fail("identity_mismatch")
	}
	file, _, _, err := api.GetFileInfoContext(ctx, q.File, 0, 0)
	if err != nil {
		switch err.Error() {
		case "invalid_auth", "token_revoked", "token_expired", "not_authed", "account_inactive":
			return fail("auth_failed")
		case "missing_scope":
			return fail("scope_denied")
		case "file_not_found", "not_visible", "access_denied", "file_deleted":
			return fail("file_denied")
		default:
			return fail("slack_error")
		}
	}
	if file == nil || file.ID != q.File {
		return fail("invalid_metadata")
	}
	switch file.Mode {
	case "tombstone", "deleted", "hidden_by_limit":
		return fail("file_denied")
	case "external":
		return fail("external_file")
	case "hosted", "snippet", "post":
		// Editable files also have private originals. Never reconstruct them from previews.
	default:
		return fail("file_unsupported")
	}
	if file.IsExternal || file.ExternalType != "" {
		return fail("external_file")
	}
	if file.Size <= 0 {
		return fail("invalid_metadata")
	}
	if file.Size > maxBytes {
		return fail("file_too_large")
	}
	media, _, err := mime.ParseMediaType(file.Mimetype)
	if err != nil || !strings.Contains(media, "/") || len(media) > 255 || len(file.Name) > 512 {
		return fail("invalid_metadata")
	}
	if media == "text/html" || media == "application/xhtml+xml" {
		return fail("file_unsupported")
	}
	// Select one original. Never try another URL or a thumbnail on failure.
	target := file.URLPrivateDownload
	if target == "" {
		target = file.URLPrivate
	}
	if target == "" {
		return fail("original_unavailable")
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Host != "files.slack.com" || u.User != nil || len(u.Path) < 2 || strings.ContainsAny(target, "#\\") {
		return fail("invalid_metadata")
	}
	body := boundedBody{remaining: file.Size}
	if err := api.GetFileContext(transport.WithOriginal(ctx, file.Size, media), target, &body); err != nil {
		switch {
		case errors.Is(err, transport.ErrUnauthenticated):
			return fail("auth_failed")
		case errors.Is(err, transport.ErrFileDenied):
			return fail("file_denied")
		default:
			return fail("invalid_download")
		}
	}
	if body.remaining != 0 {
		return fail("invalid_download")
	}
	name := file.Name
	if strings.TrimSpace(name) == "" {
		name = "file"
	}
	if err := enc.Encode(map[string]any{"request": q, "size": file.Size, "name": name, "mime": media, "original": true}); err != nil {
		return err
	}
	_, err = io.Copy(out, &body.data)
	return err
}

type boundedBody struct {
	data      bytes.Buffer
	remaining int
}

func (b *boundedBody) Write(p []byte) (int, error) {
	if len(p) > b.remaining {
		return 0, errors.New("file exceeds declared size")
	}
	b.remaining -= len(p)
	return b.data.Write(p)
}

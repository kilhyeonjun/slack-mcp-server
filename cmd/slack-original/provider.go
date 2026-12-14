package main

import (
	"os"

	"github.com/korotovsky/slack-mcp-server/pkg/provider"
	"go.uber.org/zap"
)

// The local connector owner declares which profile its connection belongs to.
// This setting is independent of the request and is never supplied by the Rust caller.
func connect(profile string) (reader, string) {
	owner := os.Getenv("SLACK_MCP_CONNECTION_PROFILE")
	if owner != "" && owner != profile {
		return nil, "identity_mismatch"
	}
	// The legacy custom transport can outlive cancellation. Do not downgrade the
	// caller's TLS policy or let an unbounded handshake start in this worker.
	if os.Getenv("SLACK_MCP_CUSTOM_TLS") != "" || os.Getenv("SLACK_MCP_SERVER_CA_INSECURE") != "" {
		return nil, "transport_error"
	}
	if os.Getenv("SLACK_MCP_XOXP_TOKEN") == "" && os.Getenv("SLACK_MCP_XOXB_TOKEN") == "" &&
		(os.Getenv("SLACK_MCP_XOXC_TOKEN") == "" || os.Getenv("SLACK_MCP_XOXD_TOKEN") == "") {
		return nil, "connection_missing"
	}
	if owner == "" {
		return nil, "identity_mismatch"
	}
	return provider.New("stdio", zap.NewNop()).Slack(), ""
}

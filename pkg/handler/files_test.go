package handler

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/require"
)

func TestMaxFileSizeMatchesRAGGuard(t *testing.T) {
	if maxFileSizeBytes != 20*1024*1024 {
		t.Fatalf("maxFileSizeBytes = %d, want 20MiB", maxFileSizeBytes)
	}
}

func TestFileDownloadURLsPreferOriginalAndFallbackToLargestThumbnail(t *testing.T) {
	file := &slack.File{
		URLPrivateDownload: "original",
		URLPrivate:         "original",
		Thumb1024:          "thumb-1024",
		Thumb960:           "thumb-960",
		Thumb64:            "thumb-64",
	}
	require.Equal(t, []string{"original", "thumb-1024", "thumb-960", "thumb-64"}, fileDownloadURLs(file))
}

func TestFileContentResultReturnsMetadataAndBase64Payload(t *testing.T) {
	payload := []byte("fixture")
	encoded := base64.StdEncoding.EncodeToString(payload)

	for _, tt := range []struct {
		name, mimetype, contentType string
	}{
		{"image", "image/png", "image"},
		{"audio", "audio/mpeg", "audio"},
		{"resource", "text/plain", "resource"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := fileContentResult(&slack.File{ID: "F_FIXTURE", Name: "fixture.bin", Mimetype: tt.mimetype}, payload)
			encodedResult, err := json.Marshal(result)
			require.NoError(t, err)

			var wire struct {
				Content []map[string]any `json:"content"`
			}
			require.NoError(t, json.Unmarshal(encodedResult, &wire))
			require.Len(t, wire.Content, 2)
			require.Equal(t, "text", wire.Content[0]["type"])
			require.NotContains(t, wire.Content[0]["text"], encoded)
			require.Equal(t, tt.contentType, wire.Content[1]["type"])
			if tt.contentType == "resource" {
				resource := wire.Content[1]["resource"].(map[string]any)
				require.Equal(t, encoded, resource["blob"])
			} else {
				require.Equal(t, encoded, wire.Content[1]["data"])
			}
		})
	}
}

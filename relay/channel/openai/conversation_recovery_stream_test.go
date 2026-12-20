package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	if err := i18n.Init(); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func TestConversationRecoveryStreamFailureSignal(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = old })
	for _, tc := range []struct {
		name, terminal string
		failed         bool
	}{
		{"EOF", "", true},
		{"bare DONE", "data: [DONE]\n\n", true},
		{"explicit failure", `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"original failure"}}}` + "\n\n", true},
		{"completed", `data: {"type":"response.completed","response":{"id":"resp_ok","status":"completed","output":[]}}` + "\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIResponses}
			info.BeginResponseDeliveryWatch()
			wire := `data: {"type":"response.output_text.delta","delta":"already visible"}` + "\n\n" + tc.terminal
			_, apiErr := OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))})
			require.Nil(t, apiErr, "already delivered errors remain in the stream")
			require.Contains(t, w.Body.String(), "already visible")
			if tc.failed {
				require.Equal(t, 1, strings.Count(w.Body.String(), `"type":"response.failed"`), "exactly one terminal failure event")
				require.NotContains(t, w.Body.String(), `"type":"response.completed"`)
				require.True(t, info.StreamStatus.ResponseFailed())
			} else {
				require.False(t, info.StreamStatus.ResponseFailed())
			}
			if tc.name == "explicit failure" {
				require.Contains(t, w.Body.String(), "original failure")
				require.NotContains(t, w.Body.String(), "upstream_stream_interrupted")
			}
		})
	}
}

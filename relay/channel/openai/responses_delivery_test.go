package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type adaptiveResponsesRecorder struct {
	*httptest.ResponseRecorder
	mu      sync.Mutex
	flushed chan struct{}
	once    sync.Once
	textAt  time.Time
}

func (w *adaptiveResponsesRecorder) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.ResponseRecorder.Write(p)
	if strings.Contains(string(p), "buffered text") {
		w.once.Do(func() { w.textAt = time.Now(); close(w.flushed) })
	}
	return n, err
}

func (w *adaptiveResponsesRecorder) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (w *adaptiveResponsesRecorder) snapshot() (string, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Body.String(), w.textAt
}

func TestAdaptiveResponsesDeliveryWindow(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	for _, scenario := range []string{"silent flush", "early failure", "early completion", "late failure", "client cancellation", "early EOF", "bare DONE"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := &adaptiveResponsesRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
				c, _ := gin.CreateTestContext(w)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
				c.Set(service.SchedulerDeliveryBufferContextKey, time.Second)
				info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, OriginModelName: "test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "test"}, RelayFormat: types.RelayFormatOpenAIResponses}
				info.BeginResponseDeliveryWatch()
				reader, writer := io.Pipe()
				done := make(chan struct{})
				var apiErr *types.NewAPIError
				go func() {
					defer close(done)
					_, apiErr = OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: reader})
				}()
				_, err := io.WriteString(writer, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_candidate\",\"status\":\"in_progress\",\"output\":[]}}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"buffered text\"}\n\n")
				require.NoError(t, err)
				synctest.Wait()
				started := time.Now()
				body, _ := w.snapshot()
				assert.Empty(t, body)
				time.Sleep(200 * time.Millisecond)
				failure := "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\"}}}\n\n"
				complete := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_candidate\",\"status\":\"completed\",\"output\":[]}}\n\n"
				switch scenario {
				case "early EOF", "bare DONE":
					if scenario == "bare DONE" {
						_, err = io.WriteString(writer, "data: [DONE]\n\n")
						require.NoError(t, err)
					}
					require.NoError(t, writer.Close())
					<-done
					require.NotNil(t, apiErr)
					body, _ := w.snapshot()
					assert.Empty(t, body, "a missing terminal cannot certify buffered output")
					assert.False(t, c.Writer.Written())
					return
				case "early failure":
					_, err = io.WriteString(writer, failure)
					require.NoError(t, err)
					<-done
					require.NotNil(t, apiErr)
					body, _ := w.snapshot()
					assert.Empty(t, body)
					assert.False(t, c.Writer.Written())
					assert.Equal(t, "server_error", info.StreamStatus.OutcomeSnapshot().ErrorCode)
					return
				case "client cancellation":
					cancel()
					<-done
					body, _ := w.snapshot()
					assert.Empty(t, body)
					assert.False(t, c.Writer.Written())
					return
				case "early completion":
					_, err = io.WriteString(writer, complete)
					require.NoError(t, err)
					require.NoError(t, writer.Close())
				}
				time.Sleep(799 * time.Millisecond)
				synctest.Wait()
				body, _ = w.snapshot()
				assert.Empty(t, body, "do not flush before the initial one-second window")
				time.Sleep(time.Millisecond)
				<-w.flushed
				body, textAt := w.snapshot()
				assert.Equal(t, time.Second, textAt.Sub(started))
				assert.Contains(t, body, "buffered text", "flush must not wait for another upstream event")
				if scenario != "early completion" {
					time.Sleep(200 * time.Millisecond)
					terminal := complete
					if scenario == "late failure" {
						terminal = failure
					}
					_, err = io.WriteString(writer, terminal)
					require.NoError(t, err)
				}
				<-done
				require.Nil(t, apiErr)
				body, _ = w.snapshot()
				if scenario == "late failure" {
					assert.Contains(t, body, "response.failed")
				} else {
					assert.Contains(t, body, "response.completed")
				}
			})
		})
	}
}

func TestCompletionGuardRetainsLateFailureAndBoundsWaiting(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	t.Setenv("RESPONSES_COMPLETION_GUARD_ENABLED", "true")
	t.Setenv("RESPONSES_COMPLETION_GUARD_SECONDS", "3")
	for _, scenario := range []string{"late failure", "late completion", "missing terminal", "deadline", "cancel", "early completion", "tool boundary"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := &adaptiveResponsesRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
				c, _ := gin.CreateTestContext(w)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
				c.Set(service.SchedulerDeliveryBufferContextKey, time.Second)
				c.Set(service.SchedulerCompletionGuardContextKey, true)
				info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, OriginModelName: "test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIResponses}
				info.BeginResponseDeliveryWatch()
				reader, writer := io.Pipe()
				defer writer.Close()
				done := make(chan struct{})
				var apiErr *types.NewAPIError
				go func() {
					defer close(done)
					_, apiErr = OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: reader})
				}()
				send := func(event string) {
					_, err := io.WriteString(writer, "data: "+event+"\n\n")
					require.NoError(t, err)
					synctest.Wait()
				}
				send(`{"type":"response.output_text.delta","delta":"buffered text"}`)
				started := time.Now()
				complete := `{"type":"response.completed","response":{"id":"resp_guard","status":"completed","output":[]}}`
				failure := `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error"}}}`
				if scenario == "early completion" {
					send(complete)
					time.Sleep(999 * time.Millisecond)
					synctest.Wait()
					text, _ := w.snapshot()
					assert.Empty(t, text)
					time.Sleep(time.Millisecond)
					<-done
					require.Nil(t, apiErr)
					text, at := w.snapshot()
					assert.Contains(t, text, "response.completed")
					assert.Equal(t, time.Second, at.Sub(started))
					return
				}
				time.Sleep(1500 * time.Millisecond)
				synctest.Wait()
				text, _ := w.snapshot()
				require.Empty(t, text, "ordinary one-second expiry must not leak an unfinished response")
				switch scenario {
				case "late failure":
					send(failure)
				case "late completion":
					send(complete)
				case "missing terminal":
					require.NoError(t, writer.Close())
					time.Sleep(time.Second)
				case "cancel":
					cancel()
				case "deadline":
					time.Sleep(1500 * time.Millisecond)
					<-w.flushed
					_, at := w.snapshot()
					assert.Equal(t, 3*time.Second, at.Sub(started))
					send(failure)
				case "tool boundary":
					send(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"c1","name":"write","arguments":"{}"}}`)
					<-w.flushed
					send(complete)
				}
				<-done
				text, _ = w.snapshot()
				switch scenario {
				case "late failure", "missing terminal", "cancel":
					require.NotNil(t, apiErr)
					assert.Empty(t, text)
					assert.False(t, c.Writer.Written())
				case "deadline":
					require.Nil(t, apiErr)
					assert.Contains(t, text, "response.failed")
				default:
					require.Nil(t, apiErr)
					assert.Contains(t, text, "response.completed")
				}
			})
		})
	}
	assert.Zero(t, responsesCompletionStreams.Load())
	assert.Zero(t, responsesCompletionBytes.Load())
}

func TestCompletionGuardCapacityAndOptOut(t *testing.T) {
	t.Setenv("RESPONSES_COMPLETION_GUARD_ENABLED", "true")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	assert.Nil(t, acquireResponsesCompletionGuard(c, true), "ineligible hosted/background work keeps normal streaming")
	c.Set(service.SchedulerCompletionGuardContextKey, true)
	a := acquireResponsesCompletionGuard(c, true)
	require.NotNil(t, a)
	defer a.release()
	b := acquireResponsesCompletionGuard(c, true)
	require.NotNil(t, b)
	defer b.release()
	assert.Nil(t, acquireResponsesCompletionGuard(c, true), "extra traffic is not queued without bounds")
	a.release()
	d := acquireResponsesCompletionGuard(c, true)
	require.NotNil(t, d)
	d.release()
	b.release()
	t.Setenv("RESPONSES_COMPLETION_GUARD_ENABLED", "false")
	assert.Nil(t, acquireResponsesCompletionGuard(c, true))
	assert.Zero(t, responsesCompletionStreams.Load())
	assert.Zero(t, responsesCompletionBytes.Load())
}

func TestCompletionGuardDiskSpillAndByteFallback(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	t.Setenv("RESPONSES_COMPLETION_GUARD_ENABLED", "true")
	t.Setenv("RESPONSES_COMPLETION_GUARD_SECONDS", "3")
	t.Setenv("RESPONSES_COMPLETION_GUARD_MAX_MB", "1")
	for _, tc := range []struct {
		name      string
		size      int
		delivered bool
	}{
		{"disk-spill-late-failure", 300 << 10, false},
		{"byte-budget-returns-to-streaming", 1100 << 10, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			t.Setenv("TMP", tmp)
			t.Setenv("TEMP", tmp)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Set(service.SchedulerDeliveryBufferContextKey, time.Second)
			c.Set(service.SchedulerCompletionGuardContextKey, true)
			info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, OriginModelName: "test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIResponses}
			info.BeginResponseDeliveryWatch()
			reader, writer := io.Pipe()
			producerDone := make(chan struct{})
			go func() {
				defer close(producerDone)
				defer writer.Close()
				_, _ = io.WriteString(writer, `data: {"type":"response.output_text.delta","delta":"`+strings.Repeat("x", tc.size)+"\"}\n\n")
				time.Sleep(1200 * time.Millisecond)
				_, _ = io.WriteString(writer, "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\"}}}\n\n")
			}()
			_, apiErr := OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: reader})
			<-producerDone
			if tc.delivered {
				require.Nil(t, apiErr)
				assert.Contains(t, w.Body.String(), "response.failed")
				assert.Contains(t, w.Body.String(), strings.Repeat("x", 256))
			} else {
				require.NotNil(t, apiErr)
				assert.Empty(t, w.Body.String())
				assert.False(t, c.Writer.Written())
			}
			files, err := os.ReadDir(tmp)
			require.NoError(t, err)
			assert.Empty(t, files, "no named spool remains after either exit")
			assert.Zero(t, responsesCompletionStreams.Load())
			assert.Zero(t, responsesCompletionBytes.Load())
		})
	}
}

func TestAdaptiveResponsesBufferLimitCommitsAndContinues(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	w := httptest.NewRecorder()
	spoolDir := t.TempDir()
	t.Setenv("TMPDIR", spoolDir)
	t.Setenv("TMP", spoolDir)
	t.Setenv("TEMP", spoolDir)
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(service.SchedulerDeliveryBufferContextKey, time.Second)
	info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIResponses}
	info.BeginResponseDeliveryWatch()
	text := strings.Repeat("x", 4<<20)
	wire := `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + text + "\"}\n\n"
	wire += `data: {"type":"response.completed","response":{"id":"resp_large","status":"completed","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"` + text + `","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"
	_, apiErr := OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))})
	require.Nil(t, apiErr)
	assert.True(t, c.Writer.Written())
	assert.Contains(t, w.Body.String(), "response.completed")
	committed := false
	for _, event := range service.RequestPolicy(c).Events() {
		if event.Decision.Action == "buffer_commit" {
			committed = true
		}
	}
	assert.True(t, committed)
	files, err := os.ReadDir(spoolDir)
	require.NoError(t, err)
	assert.Empty(t, files)
}

func TestAdaptiveResponsesDiskSpoolPreservesFailureGuardAndCleansUp(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	spoolDir := t.TempDir()
	t.Setenv("TMPDIR", spoolDir)
	t.Setenv("TMP", spoolDir)
	t.Setenv("TEMP", spoolDir)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(service.SchedulerDeliveryBufferContextKey, time.Second)
	info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIResponses}
	info.BeginResponseDeliveryWatch()
	text := strings.Repeat("x", 512<<10)
	wire := `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + text + "\"}\n\n"
	wire += `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error"}}}` + "\n\n"
	_, apiErr := OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))})
	require.NotNil(t, apiErr)
	assert.Equal(t, service.SchedulerDeliveryFailureCode, apiErr.GetErrorCode())
	assert.False(t, c.Writer.Written(), "a failure inside the one-second window remains uncommitted")
	files, err := os.ReadDir(spoolDir)
	require.NoError(t, err)
	assert.Empty(t, files, "temporary response chunks are removed when the request ends")
}

func TestResponsesDeliveryBufferSpillsPrivatelyAndReplaysInOrder(t *testing.T) {
	spoolDir := t.TempDir()
	t.Setenv("TMPDIR", spoolDir)
	t.Setenv("TMP", spoolDir)
	t.Setenv("TEMP", spoolDir)
	var buffer responsesDeliveryBuffer
	t.Cleanup(func() { require.NoError(t, buffer.close()) })
	event := dto.ResponsesStreamResponse{Type: "response.output_text.delta"}
	first := `{"type":"response.output_text.delta","delta":"` + strings.Repeat("a", 200<<10) + `"}`
	second := `{"type":"response.output_text.delta","delta":"` + strings.Repeat("b", 200<<10) + `"}`
	err := buffer.append(event, first)
	require.NoError(t, err)
	err = buffer.append(event, second)
	require.NoError(t, err)
	require.NotNil(t, buffer.file, "buffer beyond the memory budget must spill to disk")
	file, path := buffer.file, buffer.path
	stat, err := file.Stat()
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0600), stat.Mode().Perm())
	}
	assert.Greater(t, buffer.spoolSize, int64(responsesDeliveryMemoryLimit))
	var replayed []string
	require.NoError(t, buffer.replay(func(_ string, data io.Reader, _ int64) error {
		body, err := io.ReadAll(data)
		replayed = append(replayed, string(body))
		return err
	}))
	assert.Equal(t, []string{first, second}, replayed)
	_, err = os.Stat(path)
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = file.Stat()
	assert.Error(t, err, "temporary file descriptor must be closed after replay")
}

func TestResponsesDiskReplayPreservesSSEFraming(t *testing.T) {
	payload := `{"type":"response.output_text.delta","delta":"` + strings.Repeat("a", 32<<10) + `"}` + "\r\n"
	direct, streamed := httptest.NewRecorder(), httptest.NewRecorder()
	a, _ := gin.CreateTestContext(direct)
	b, _ := gin.CreateTestContext(streamed)
	a.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	b.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	require.NoError(t, helper.ResponseChunkData(a, dto.ResponsesStreamResponse{Type: "response.output_text.delta"}, payload))
	require.NoError(t, helper.ResponseChunkReader(b, "response.output_text.delta", strings.NewReader(payload), int64(len(payload))))
	assert.Equal(t, direct.Body.String(), streamed.Body.String())
	assert.Equal(t, direct.Header().Get("Content-Type"), streamed.Header().Get("Content-Type"))
}

func TestResponsesDiskGuardWaitsFullSecondAndCleansEveryExit(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	for _, scenario := range []string{"success", "failure", "cancel", "disk unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			if scenario == "disk unavailable" {
				dir += "/not-a-directory"
				require.NoError(t, os.WriteFile(dir, []byte("occupied"), 0600))
			}
			t.Setenv("TMPDIR", dir)
			t.Setenv("TMP", dir)
			t.Setenv("TEMP", dir)
			synctest.Test(t, func(t *testing.T) {
				w := &adaptiveResponsesRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
				c, _ := gin.CreateTestContext(w)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
				c.Set(service.SchedulerDeliveryBufferContextKey, time.Second)
				info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIResponses}
				info.BeginResponseDeliveryWatch()
				reader, writer := io.Pipe()
				defer writer.Close()
				done := make(chan struct{})
				var apiErr *types.NewAPIError
				go func() {
					defer close(done)
					_, apiErr = OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: reader})
				}()
				text := "buffered text" + strings.Repeat("x", 512<<10)
				start := time.Now()
				_, err := io.WriteString(writer, `data: {"type":"response.output_text.delta","delta":"`+text+"\"}\n\n")
				require.NoError(t, err)
				synctest.Wait()
				body, _ := w.snapshot()
				require.Empty(t, body)
				time.Sleep(200 * time.Millisecond)
				if scenario == "cancel" {
					cancel()
					<-done
					body, _ = w.snapshot()
					require.Empty(t, body)
					return
				}
				if scenario == "failure" {
					_, err = io.WriteString(writer, "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\"}}}\n\n")
					require.NoError(t, err)
					<-done
					require.NotNil(t, apiErr)
					body, _ = w.snapshot()
					require.Empty(t, body)
					return
				}
				time.Sleep(799 * time.Millisecond)
				synctest.Wait()
				body, _ = w.snapshot()
				require.Empty(t, body, "neither large data nor storage pressure may shorten the guard")
				time.Sleep(time.Millisecond)
				<-w.flushed
				_, delivered := w.snapshot()
				require.Equal(t, time.Second, delivered.Sub(start))
				_, err = io.WriteString(writer, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"done\",\"status\":\"completed\",\"output\":[]}}\n\n")
				require.NoError(t, err)
				<-done
				require.Nil(t, apiErr)
			})
			if scenario != "disk unavailable" {
				files, err := os.ReadDir(dir)
				require.NoError(t, err)
				require.Empty(t, files)
			}
		})
	}
}

func TestResponsesDeliveryBoundary(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = old })
	created := `{"type":"response.created","response":{"id":"resp_abandoned","status":"in_progress","output":[]}}`
	failed := `{"type":"response.failed","response":{"status":"failed","error":{"type":"server_error","code":"overloaded"},"usage":{"input_tokens":100,"output_tokens":0}}}`
	completed := `{"type":"response.completed","response":{"id":"resp_ok","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":2}}}`
	for _, tc := range []struct {
		name      string
		events    []string
		fail      bool
		delivered bool
		phase     string
		skip      bool
	}{
		{"top level validation rejection", []string{created, `{"type":"error","code":"invalid_request_error"}`}, true, false, "before_delivery", true},
		{"output limit incomplete", []string{created, `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`}, true, false, "before_delivery", true},
		{"early failure", []string{created, failed}, true, false, "before_delivery", false},
		{"preamble EOF", []string{created}, true, false, "before_delivery", false},
		{"bare DONE", []string{created, "[DONE]"}, true, false, "before_delivery", false},
		{"malformed event", []string{created, `{bad`}, true, false, "before_delivery", false},
		{"null event", []string{created, `null`}, true, false, "before_delivery", false},
		{"empty object event", []string{created, `{}`}, true, false, "before_delivery", false},
		{"missing output item", []string{created, `{"type":"response.output_item.added"}`}, true, false, "before_delivery", false},
		{"missing content part", []string{created, `{"type":"response.content_part.added"}`}, true, false, "before_delivery", false},
		{"completion without response", []string{created, `{"type":"response.completed"}`}, true, false, "before_delivery", false},
		{"completion without terminal status", []string{created, `{"type":"response.completed","response":{"status":"in_progress"}}`}, true, false, "before_delivery", false},
		{"created falsely claims completed", []string{`{"type":"response.created","response":{"status":"completed","output":[]}}`}, true, false, "before_delivery", false},
		{"completion carries error", []string{created, `{"type":"response.completed","response":{"status":"completed","error":{"code":"server_error"}}}`}, true, false, "before_delivery", false},
		{"untyped error envelope", []string{created, `{"error":{"code":"server_error","message":"failed"}}`}, true, false, "before_delivery", false},
		{"untyped nested response error", []string{created, `{"response":{"status":"failed","error":{"code":"server_error"}}}`}, true, false, "before_delivery", false},
		{"empty text delta then failure", []string{created, `{"type":"response.output_text.delta","delta":""}`, failed}, true, false, "before_delivery", false},
		{"empty reasoning delta then failure", []string{created, `{"type":"response.reasoning_summary_text.delta","delta":""}`, failed}, true, false, "before_delivery", false},
		{"empty item done then failure", []string{created, `{"type":"response.output_item.done","item":{"type":"message","content":[]}}`, failed}, true, false, "before_delivery", false},
		{"code only validation rejection", []string{created, `{"type":"error","code":"missing_required_parameter"}`}, true, false, "before_delivery", true},
		{"content policy type rejection", []string{created, `{"type":"error","error":{"type":"content_policy_violation"}}`}, true, false, "before_delivery", true},
		{"BPS bridge schema failure is not client validation", []string{created, `{"type":"error","error":{"type":"invalid_request_error","code":"basispoints_protocol_error"}}`}, true, false, "before_delivery", false},
		{"validation rejection", []string{created, `{"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error"}}}`}, true, false, "before_delivery", true},
		{"empty successful response", []string{created, completed}, false, true, "", false},
		{"text then failure", []string{created, `{"type":"response.output_text.delta","delta":"visible"}`, failed}, false, true, "after_delivery", false},
		{"reasoning then failure", []string{created, `{"type":"response.reasoning_summary_text.delta","delta":"thinking"}`, failed}, false, true, "after_delivery", false},
		{"tool then failure", []string{created, `{"type":"response.output_item.added","item":{"type":"function_call","name":"send","call_id":"call_1","arguments":""}}`, failed}, false, true, "after_delivery", false},
		{"unknown event commits", []string{created, `{"type":"vendor.action","action":"run"}`, failed}, false, true, "after_delivery", false},
		{"refusal done uses refusal field", []string{created, `{"type":"response.refusal.done","refusal":"cannot comply"}`, failed}, false, true, "after_delivery", false},
		{"encrypted output commits", []string{created, `{"type":"response.output_item.done","item":{"type":"reasoning","summary":[],"encrypted_content":"opaque"}}`, failed}, false, true, "after_delivery", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, OriginModelName: "gpt-4o", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}, RelayFormat: types.RelayFormatOpenAIResponses}
			info.SetEstimatePromptTokens(123)
			info.BeginResponseDeliveryWatch()
			var wire strings.Builder
			for _, event := range tc.events {
				wire.WriteString("data: " + event + "\n\n")
			}
			usage, err := OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire.String()))})
			assert.Equal(t, tc.delivered, c.Writer.Written())
			if tc.fail {
				require.NotNil(t, err)
				assert.Equal(t, service.SchedulerDeliveryFailureCode, err.GetErrorCode())
				assert.Nil(t, usage)
				assert.Empty(t, w.Body.String())
				assert.Equal(t, tc.skip, types.IsSkipRetryError(err))
			} else {
				require.Nil(t, err)
				require.NotNil(t, usage)
				assert.Contains(t, w.Body.String(), created)
			}
			events := service.RequestPolicy(c).Events()
			if tc.phase != "" {
				require.NotEmpty(t, events)
				require.NotNil(t, events[len(events)-1].Delivery)
				assert.Equal(t, tc.phase, events[len(events)-1].Delivery.Phase)
			}
		})
	}
}

func TestResponsesDeliveryPreservesFailureCauseAndTerminalBoundary(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	for _, tc := range []struct {
		name      string
		failure   string
		code      string
		delivered bool
	}{
		{"nested authentication", `{"type":"error","error":{"type":"authentication_error","code":"invalid_api_key"}}`, "invalid_api_key", false},
		{"untyped BPS", `{"error":{"type":"server_error","code":"basispoints_delivery_timeout"}}`, "basispoints_delivery_timeout", false},
		{"BPS protocol", `{"type":"response.failed","response":{"status":"failed","error":{"code":"basispoints_protocol_error"}}}`, "basispoints_protocol_error", false},
		{"encrypted continuation", `{"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","code":"encrypted_context_invalid"}}}`, "encrypted_context_invalid", false},
		{"failure after text prevents later completion", `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error"}}}`, "server_error", true},
		{"error mislabeled completed after text", `{"type":"response.completed","response":{"status":"completed","error":{"code":"server_error"}}}`, "server_error", true},
		{"untyped error after text", `{"error":{"code":"server_error"}}`, "server_error", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, OriginModelName: "gpt-4o", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}, RelayFormat: types.RelayFormatOpenAIResponses}
			info.BeginResponseDeliveryWatch()
			wire := ""
			if tc.delivered {
				wire = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n"
			}
			wire += "data: " + tc.failure + "\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n"
			_, apiErr := OaiResponsesStreamHandler(c, info, &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))})
			if tc.delivered {
				require.Nil(t, apiErr)
			} else {
				require.NotNil(t, apiErr)
			}
			assert.Equal(t, tc.delivered, c.Writer.Written())
			assert.Equal(t, "failed", info.StreamStatus.ResponseOutcome())
			assert.Equal(t, tc.code, info.StreamStatus.OutcomeSnapshot().ErrorCode)
			assert.NotContains(t, w.Body.String(), "response.completed")
			events := service.RequestPolicy(c).Events()
			require.NotEmpty(t, events)
			assert.Equal(t, tc.code, events[len(events)-1].ErrorCode)
		})
	}
}

func TestResponsesJSONFailureDoesNotDeliverSuccess(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		code string
		skip bool
	}{
		{"code only provider error", `{"error":{"code":"basispoints_delivery_timeout","message":"not delivered"}}`, "basispoints_delivery_timeout", false},
		{"failed status without error", `{"id":"resp_bad","status":"failed","output":[]}`, string(service.SchedulerDeliveryFailureCode), false},
		{"null response", `null`, string(types.ErrorCodeBadResponseBody), false},
		{"client schema rejection", `{"error":{"code":"missing_required_parameter","message":"missing input"}}`, "missing_required_parameter", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			usage, apiErr := OaiResponsesHandler(c, &relaycommon.RelayInfo{}, &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))})
			require.NotNil(t, apiErr)
			assert.Nil(t, usage)
			assert.False(t, c.Writer.Written())
			assert.Empty(t, w.Body.String())
			assert.Equal(t, tc.code, string(apiErr.GetErrorCode()))
			assert.Equal(t, tc.skip, types.IsSkipRetryError(apiErr))
			if tc.skip {
				assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			} else {
				assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
			}
		})
	}
}

func TestFixedGatewayRejectsUndeliveredFaults(t *testing.T) {
	t.Setenv("HC_V7_REQUIRE_ACTIVE", "true")
	previous := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previous })
	for _, tc := range []struct {
		name, body             string
		chat, stream, rejected bool
	}{
		{"chat stream failure before first token", "data: {\"error\":{\"message\":\"private-marker\",\"type\":\"server_error\"}}\n\ndata: [DONE]\n\n", true, true, false},
		{"chat role and failed protocol", "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: {\"type\":\"error\",\"message\":\"private-marker\",\"code\":\"content_blocked\"}\n\n", true, true, true},
		{"chat missing terminal", "data: {\"choices\":[{\"delta\":{\"content\":\"private-marker\"}}]}\n\ndata: [DONE]\n\n", true, true, false},
		{"chat corrupt frame", "data: private-marker\n\n", true, true, false},
		{"chat structured fault inside content", `{"choices":[{"message":{"role":"assistant","content":[{"type":"error","error":{"message":"private-marker","type":"server_error"}}]},"finish_reason":"stop"}]}`, true, false, false},
		{"chat nested rejection after text", `{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"error","error":{"code":"content_policy_violation","message":"private-marker"}}]},"finish_reason":"stop"}]}`, true, false, true},
		{"responses faulty output item", `{"status":"completed","output":[{"type":"error","error":{"message":"private-marker","type":"server_error"}}]}`, false, false, false},
		{"responses rejection after first output", `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"a"}]},{"type":"error","error":{"code":"content_policy_violation","message":"private-marker"}}]}`, false, false, true},
		{"responses event with bad nested item", "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"error\",\"error\":{\"message\":\"private-marker\",\"type\":\"server_error\"}}]}]}}\n\n", false, true, false},
		{"responses faulty content part", "data: {\"type\":\"response.content_part.added\",\"part\":{\"type\":\"error\",\"error\":{\"code\":\"content_policy_violation\",\"message\":\"private-marker\"}}}\n\n", false, true, true},
		{"responses incomplete technical fault", `{"status":"incomplete","incomplete_details":{"reason":"server_error","message":"private-marker"},"output":[]}`, false, false, false},
		{"responses incomplete moderation", `{"status":"incomplete","incomplete_details":{"reason":"content_filter","message":"private-marker"},"output":[]}`, false, false, true},
		{"responses SSE incomplete moderation", "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"content_filter\",\"message\":\"private-marker\"},\"output\":[]}}\n\n", false, true, true},
		{"responses SSE technical incomplete", "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"server_error\",\"message\":\"private-marker\"},\"output\":[]}}\n\n", false, true, false},
		{"responses provider cancellation", "data: {\"type\":\"response.cancelled\",\"response\":{\"status\":\"cancelled\",\"message\":\"private-marker\",\"output\":[]}}\n\n", false, true, false},
		{"chat empty json", "{}", true, false, false},
		{"chat choice rejected", `{"choices":[{"message":{},"error":{"code":"content_blocked","message":"private-marker"}}]}`, true, false, true},
		{"chat failed finish", `{"choices":[{"message":{"content":"private-marker"},"finish_reason":"failed"}]}`, true, false, false},
		{"chat stream nested error", "data: {\"choices\":[{\"delta\":{\"error\":{\"type\":\"invalid_request_error\",\"message\":\"private-marker\"}}}]}\n\n", true, true, true},
		{"response empty completion", "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n", false, true, false},
		{"response empty object", `{"status":"completed","output":[{}]}`, false, false, false},
		{"response empty message", `{"status":"completed","output":[{"type":"message","content":[]}]}`, false, false, false},
		{"chat invalid json", "private-marker", true, false, false},
		{"chat no type", `{"error":{"message":"private-marker"}}`, true, false, false},
		{"chat context", `{"error":{"type":"invalid_request_error","message":"private-marker","code":"context_length_exceeded"}}`, true, false, true},
		{"responses empty body", "", false, false, false},
		{"responses missing output", `{"message":"private-marker"}`, false, false, false},
		{"responses wrong envelope", `{"type":"response.failed","response":{"error":{"message":"private-marker"}}}`, false, false, false},
		{"responses capacity mislabeled validation", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"type\":\"invalid_request_error\",\"code\":\"model_not_found\",\"message\":\"private-marker\"}}}\n\n", false, true, false},
		{"responses policy with no structured code", "data: {\"type\":\"error\",\"message\":\"Request blocked by content safety policy. private-marker\"}\n\n", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			path, format := "/v1/responses", types.RelayFormat(types.RelayFormatOpenAIResponses)
			if tc.chat {
				path, format = "/v1/chat/completions", types.RelayFormatOpenAI
			}
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			info := &relaycommon.RelayInfo{IsStream: tc.stream, DisablePing: true, OriginModelName: "test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "test"}, RelayFormat: format}
			res := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}
			var usage *dto.Usage
			var err *types.NewAPIError
			switch {
			case tc.chat && tc.stream:
				usage, err = OaiStreamHandler(c, info, res)
			case tc.chat:
				usage, err = OpenaiHandler(c, info, res)
			case tc.stream:
				info.BeginResponseDeliveryWatch()
				usage, err = OaiResponsesStreamHandler(c, info, res)
			default:
				usage, err = OaiResponsesHandler(c, info, res)
			}
			assert.Nil(t, usage)
			assert.False(t, c.Writer.Written())
			assert.Empty(t, w.Body.String())
			require.NotNil(t, err)
			assert.Equal(t, tc.rejected, types.IsSkipRetryError(err))
			if tc.rejected {
				assert.Equal(t, 400, err.StatusCode)
			} else {
				assert.Equal(t, 502, err.StatusCode)
			}
		})
	}
}

func TestFixedGatewayCommittedStreamFailure(t *testing.T) {
	t.Setenv("HC_V7_REQUIRE_ACTIVE", "true")
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	for _, chat := range []bool{false, true} {
		path, format := "/v1/responses", types.RelayFormat(types.RelayFormatOpenAIResponses)
		if chat {
			path, format = "/v1/chat/completions", types.RelayFormatOpenAI
		}
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, OriginModelName: "test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "test"}, RelayFormat: format}
			info.BeginResponseDeliveryWatch()
			_, err := c.Writer.Write([]byte("data: visible text\n\n"))
			require.NoError(t, err)
			body := "data: {\"type\":\"error\",\"error\":{\"message\":\"private-marker\",\"code\":\"upstream_error\"}}\n\ndata: [DONE]\n\n"
			res := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			handler := OaiResponsesStreamHandler
			if chat {
				handler = OaiStreamHandler
			}
			_, apiErr := handler(c, info, res)
			require.Nil(t, apiErr)
			assert.Contains(t, w.Body.String(), "visible text")
			assert.NotContains(t, w.Body.String(), "private-marker")
			assert.NotContains(t, w.Body.String(), "[DONE]")
			assert.Contains(t, w.Body.String(), "upstream_stream_interrupted")
			assert.True(t, info.StreamStatus.ResponseFailed())
		})
	}
}

func TestFixedGatewayKeepsDeliverableOutput(t *testing.T) {
	t.Setenv("HC_V7_REQUIRE_ACTIVE", "true")
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	for _, tc := range []struct {
		name           string
		chat, stream   bool
		body, expected string
	}{
		{"normal error discussion is not a provider fault", true, false, `{"choices":[{"message":{"role":"assistant","content":"upstream error: content blocked"},"finish_reason":"stop"}]}`, "content blocked"},
		{"chat function", true, false, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"type":"function","function":{"name":"sample_tool","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "sample_tool"},
		{"chat refusal", true, false, `{"choices":[{"message":{"role":"assistant","refusal":"declined","content":null},"finish_reason":"stop"}]}`, "declined"},
		{"chat length", true, true, `{"choices":[{"delta":{"role":"assistant"}}]}
{"choices":[{"delta":{"content":"fragment"}}]}
{"choices":[{"delta":{},"finish_reason":"length"}]}
{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}
[DONE]`, "fragment"},
		{"chat tool delta", true, true, `{"choices":[{"delta":{"role":"assistant"}}]}
{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_offline","type":"function","function":{"name":"sample_tool","arguments":"{}"}}]}}]}
{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}
[DONE]`, "sample_tool"},
		{"responses call", false, false, `{"status":"completed","output":[{"type":"function_call","name":"sample_tool","arguments":"{}"}]}`, "sample_tool"},
		{"responses background", false, false, `{"id":"task_offline","status":"queued","output":[]}`, "task_offline"},
		{"responses limit", false, true, `{"type":"response.output_text.delta","delta":"fragment"}
{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`, "fragment"},
		{"responses delta then terminal", false, true, `{"type":"response.output_text.delta","delta":"fragment"}
{"type":"response.completed","response":{"status":"completed","output":[]}}`, "fragment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			path, format := "/v1/responses", types.RelayFormat(types.RelayFormatOpenAIResponses)
			handler := OaiResponsesHandler
			if tc.chat {
				path, format = "/v1/chat/completions", types.RelayFormatOpenAI
				handler = OpenaiHandler
			}
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			info := &relaycommon.RelayInfo{IsStream: tc.stream, DisablePing: true, OriginModelName: "test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "test"}, RelayFormat: format}
			body := tc.body
			if tc.stream {
				c.Set(service.SchedulerDeliveryBufferContextKey, time.Millisecond)
				info.BeginResponseDeliveryWatch()
				body = "data: " + strings.ReplaceAll(tc.body, "\n", "\n\ndata: ") + "\n\n"
				if tc.chat {
					handler = OaiStreamHandler
				} else {
					handler = OaiResponsesStreamHandler
				}
			}
			res := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
			usage, err := handler(c, info, res)
			require.Nil(t, err)
			require.NotNil(t, usage)
			assert.True(t, c.Writer.Written())
			assert.Contains(t, w.Body.String(), tc.expected)
			assert.NotContains(t, w.Body.String(), "upstream_stream_interrupted")
			if tc.chat && tc.stream {
				assert.Equal(t, 1, strings.Count(w.Body.String(), "[DONE]"))
				assert.Equal(t, 1, strings.Count(w.Body.String(), tc.expected))
				if tc.name == "chat length" {
					assert.NotContains(t, w.Body.String(), "prompt_tokens")
					assert.Equal(t, 3, usage.PromptTokens)
					assert.Equal(t, 5, usage.CompletionTokens)
				}
			}
		})
	}
}

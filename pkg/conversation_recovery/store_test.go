package conversationrecovery

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func completed(id, encrypted, text string) []byte {
	output := []any{map[string]any{"type": "reasoning", "id": "reason_" + id, "encrypted_content": encrypted}, map[string]any{"type": "message", "id": "msg_" + id, "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}}}
	b, _ := common.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "status": "completed", "output": output}})
	return b
}

func TestLossyPrivateInputPreservesVisibleHistoryAndCompletedTools(t *testing.T) {
	body := []byte(`{"model":"test","instructions":"keep instructions","previous_response_id":"resp-old","stream":true,"temperature":0,"max_output_tokens":123,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}},{"type":"custom","name":"runner"}],"input":[{"type":"reasoning","id":"rs-private","encrypted_content":"opaque-secret","summary":[{"type":"summary_text","text":"private reasoning summary"}],"status":"completed"},{"type":"compaction","id":"cmp-old","encrypted_content":"compact-secret"},{"type":"compaction_summary","encrypted_content":"summary-secret","summary":"provider summary"},{"role":"developer","content":"keep developer"},{"role":"user","content":"keep question"},{"type":"function_call","id":"fc-old","call_id":"call-a","name":"lookup","arguments":"{}","status":"completed"},{"type":"function_call_output","call_id":"call-a","output":"lookup result"},{"type":"custom_tool_call","id":"ct-old","call_id":"call-b","name":"runner","input":"print(1)"},{"type":"custom_tool_call_output","call_id":"call-b","output":"1"},{"role":"assistant","content":"keep answer"},{"type":"reasoning","id":"rs-public","summary":[{"type":"summary_text","text":"public summary"}]},{"role":"user","content":"continue"}]}`)
	original := string(body)
	derived, removed, reason := LossyPrivateInput(body, len(body))
	require.Empty(t, reason)
	assert.Equal(t, 5, removed)
	assert.Equal(t, original, string(body), "deriving a fallback must not mutate canonical input")
	root := gjson.ParseBytes(derived)
	assert.False(t, root.Get("previous_response_id").Exists())
	for _, key := range []string{"model", "instructions", "stream", "temperature", "max_output_tokens", "tools"} {
		assert.JSONEq(t, string(canonicalValue(gjson.ParseBytes(body).Get(key))), root.Get(key).Raw)
	}
	for _, secret := range []string{"rs-private", "opaque-secret", "private reasoning summary", "compact-secret", "cmp-old", "summary-secret", "provider summary", "fc-old", "ct-old", "rs-public"} {
		assert.NotContains(t, string(derived), secret)
	}
	items := root.Get("input").Array()
	require.Len(t, items, 9)
	assert.Equal(t, "developer", items[0].Get("role").String())
	assert.Equal(t, "keep question", items[1].Get("content.0.text").String())
	assert.Equal(t, "function_call", items[2].Get("type").String())
	assert.Equal(t, "call-a", items[2].Get("call_id").String())
	assert.Equal(t, "function_call_output", items[3].Get("type").String())
	assert.Equal(t, "lookup result", items[3].Get("output").String())
	assert.Equal(t, "custom_tool_call", items[4].Get("type").String())
	assert.Equal(t, "custom_tool_call_output", items[5].Get("type").String())
	assert.Equal(t, "1", items[5].Get("output").String())
	assert.Equal(t, "public summary", items[7].Get("content.0.text").String())
	assert.Equal(t, "continue", items[8].Get("content.0.text").String())
}

func TestLossyPrivateInputRejectsUnsafeOrIncompleteHistory(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"unmatched call", `[{"type":"function_call","call_id":"a","name":"f","arguments":"{}"}]`, "incomplete_tool_history"},
		{"output before call", `[{"type":"function_call_output","call_id":"a","output":"ok"},{"type":"function_call","call_id":"a","name":"f","arguments":"{}"}]`, "incomplete_tool_history"},
		{"mismatched tool kind", `[{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"custom_tool_call_output","call_id":"a","output":"ok"}]`, "incomplete_tool_history"},
		{"duplicate output", `[{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":"ok"},{"type":"function_call_output","call_id":"a","output":"ok"}]`, "incomplete_tool_history"},
		{"reused call id", `[{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":"ok"},{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":"ok"}]`, "incomplete_tool_history"},
		{"nonstring call id", `[{"type":"function_call","call_id":12,"name":"f","arguments":"{}"},{"type":"function_call_output","call_id":12,"output":"ok"}]`, "tool_call_fields"},
		{"nonstring output", `[{"type":"custom_tool_call","call_id":"a","name":"f","input":"x"},{"type":"custom_tool_call_output","call_id":"a","output":{}}]`, "tool_output_shape"},
		{"tool action", `[{"type":"web_search_call","id":"search-old"},{"role":"user","content":"continue"}]`, "tool_or_unknown_action"},
		{"resource reference", `[{"type":"item_reference","id":"item-old"},{"role":"user","content":"continue"}]`, "tool_or_unknown_action"},
		{"unknown encrypted message", `[{"role":"user","content":"continue","encrypted_content":"unknown"}]`, "unknown_private_item"},
		{"only private state", `[{"type":"reasoning","id":"rs-old","encrypted_content":"opaque"}]`, "empty_context"},
		{"nonencrypted compaction", `[{"type":"compaction","summary":"unknown private format"},{"role":"user","content":"continue"}]`, "unknown_compaction"},
		{"nonencrypted compaction summary", `[{"type":"compaction_summary","summary":"unknown private format"},{"role":"user","content":"continue"}]`, "unknown_compaction"},
		{"malformed compaction", `[{"type":"compaction","encrypted_content":{}},{"role":"user","content":"continue"}]`, "unknown_compaction"},
		{"only empty pair", `[{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":""}]`, "empty_context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"test","previous_response_id":"resp-old","input":` + tc.input + `}`)
			original := string(body)
			derived, removed, reason := LossyPrivateInput(body, len(body))
			assert.Nil(t, derived)
			assert.Zero(t, removed)
			assert.Equal(t, tc.want, reason)
			assert.Equal(t, original, string(body))
		})
	}
	for _, body := range []string{
		`{"input":"continue","previous_response_id":"resp-old","background":true}`,
		`{"input":"continue","previous_response_id":"resp-old","tools":[{"type":"web_search"}]}`,
		`{"input":"continue","previous_response_id":"resp-old","conversation":"conv-old"}`,
		`{"input":"first","input":"second","previous_response_id":"resp-old"}`,
	} {
		derived, _, reason := LossyPrivateInput([]byte(body), len(body))
		assert.Nil(t, derived)
		assert.NotEmpty(t, reason)
	}
	body := []byte(`{"input":"continue","previous_response_id":"resp-old"}`)
	derived, _, reason := LossyPrivateInput(body, len(body)-1)
	assert.Nil(t, derived)
	assert.Equal(t, "size_limit", reason)
	derived, removed, reason := LossyPrivateInput(body, len(body))
	require.Empty(t, reason)
	assert.Equal(t, 1, removed)
	assert.Equal(t, "continue", gjson.GetBytes(derived, "input").String())
}

func capture(t *testing.T, s *Store, scope string, body []byte, id, encrypted, text string, channel int) {
	t.Helper()
	a, err := s.Prepare(scope, body)
	require.NoError(t, err)
	require.Equal(t, "capture_ready", a.Reason)
	identity := ""
	if s.cfg.ProducerIdentity != nil {
		identity, _ = s.cfg.ProducerIdentity(channel)
	}
	require.NoError(t, s.StartAttempt(a, channel, identity))
	s.Observe(a, completed(id, encrypted, text))
	require.NoError(t, s.Complete(a, channel, true, false))
}

func TestRecoveryRebuildRestartAndMigratedContinuation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Path = t.TempDir()
	s, err := New(cfg)
	require.NoError(t, err)
	scope := "user:1/token:2/model:astra/group:default/session:chat1"
	capture(t, s, scope, []byte(`{"model":"astra","instructions":"old instruction","input":"first question"}`), "r1", "opaqueA", "first answer", 17)
	body := []byte(`{"model":"astra","instructions":"current instruction","previous_response_id":"r1","input":"second question","stream":true,"background":false,"temperature":0}`)
	a, err := s.Prepare(scope, body)
	require.NoError(t, err)
	require.False(t, a.Reconstructed)
	assert.Equal(t, body, a.Body)
	require.NoError(t, s.StartAttempt(a, 17))
	s.Observe(a, []byte(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"partial bad answer"}`))
	s.Observe(a, []byte(`{"type":"response.failed","response":{"id":"failed_id","status":"failed"}}`))
	require.NoError(t, s.FinishAttempt(a, 17, false, true))
	require.NoError(t, s.Complete(a, 17, false, true))
	require.NoError(t, s.Close())
	s, err = New(cfg)
	require.NoError(t, err)
	retry, err := s.Prepare(scope, body)
	require.NoError(t, err)
	require.True(t, retry.Recovery)
	assert.Equal(t, []int{17}, retry.Excluded)
	root := gjson.ParseBytes(retry.Body)
	assert.False(t, root.Get("previous_response_id").Exists())
	assert.Equal(t, "current instruction", root.Get("instructions").String())
	assert.Equal(t, "false", root.Get("background").Raw)
	assert.Equal(t, "0", root.Get("temperature").Raw)
	assert.Equal(t, 3, len(root.Get("input").Array()))
	assert.NotContains(t, string(retry.Body), "opaqueA")
	assert.NotContains(t, string(retry.Body), "partial bad answer")
	require.Error(t, s.StartAttempt(retry, 17))
	require.NoError(t, s.StartAttempt(retry, 18))
	s.Observe(retry, completed("r2", "opaqueB", "second answer"))
	require.NoError(t, s.Complete(retry, 18, true, false))
	// Downstream retains old opaque A history plus the new B history. Their
	// successful checkpoints establish a single lineage; it can stay on B.
	nextBody := []byte(`{"model":"astra","input":[{"role":"user","content":"first question"},{"type":"reasoning","id":"reason_r1","encrypted_content":"opaqueA"},{"role":"assistant","content":"first answer"},{"role":"user","content":"second question"},{"type":"reasoning","id":"reason_r2","encrypted_content":"opaqueB"},{"role":"assistant","content":"second answer"},{"role":"user","content":"third question"}]}`)
	next, err := s.Prepare(scope, nextBody)
	require.NoError(t, err)
	require.True(t, next.Reconstructed, next.Reason)
	assert.False(t, next.Recovery)
	assert.Equal(t, 18, next.PreferredChannel)
	assert.Len(t, gjson.GetBytes(next.Body, "input").Array(), 5)
	assert.NotContains(t, string(next.Body), "opaque")
	s.Cancel(next)
	intact, err := s.PrepareOriginal(scope, nextBody)
	require.NoError(t, err)
	assert.False(t, intact.Reconstructed, "a successful migration is not permission to rewrite every later turn")
	assert.Equal(t, nextBody, intact.Body)
	s.Cancel(intact)
	unknown, err := s.Prepare(scope, []byte(`{"model":"astra","previous_response_id":"failed_id","input":"continue"}`))
	require.NoError(t, err)
	assert.Equal(t, "unknown_previous_response", unknown.Reason)
}

func TestRecoverySafetyAndScope(t *testing.T) {
	s, err := New(DefaultConfig())
	require.NoError(t, err)
	capture(t, s, "one", []byte(`{"model":"m","input":"original"}`), "r1", "private1", "answer", 1)
	capture(t, s, "one", []byte(`{"model":"m","input":"different branch"}`), "r2", "private2", "other answer", 2)
	cases := []struct{ name, scope, body, reason string }{
		{"other tenant", "two", `{"model":"m","previous_response_id":"r1","input":"q"}`, "unknown_previous_response"},
		{"unknown encrypted", "one", `{"model":"m","input":[{"type":"reasoning","encrypted_content":"unknown"},{"role":"user","content":"q"}]}`, "unknown_private_history"},
		{"mixed branch", "one", `{"model":"m","input":[{"type":"reasoning","encrypted_content":"private1"},{"type":"reasoning","encrypted_content":"private2"},{"role":"user","content":"q"}]}`, "conflicting_private_history"},
		{"hosted tool", "one", `{"model":"m","input":"q","tools":[{"type":"web_search"}]}`, "hosted_tool_not_recoverable"},
		{"file reference", "one", `{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_id":"f1"}]}]}`, "provider_resource_not_recoverable"},
		{"missing tool result", "one", `{"model":"m","input":[{"type":"function_call","call_id":"c1","name":"send","arguments":"{}"}]}`, "incomplete_tool_history"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, err := s.Prepare(tc.scope, []byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, tc.reason, a.Reason)
			assert.False(t, a.Reconstructed)
			assert.Equal(t, tc.body, string(a.Body))
		})
	}
}

func TestRecoveryAttemptBudgetExpiryAndConcurrentDuplicate(t *testing.T) {
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.Now = func() time.Time { return now }
	cfg.MaxAttempts = 3
	s, err := New(cfg)
	require.NoError(t, err)
	body := []byte(`{"model":"m","input":"hello","prompt_cache_key":"conversation1"}`)
	a, err := s.Prepare("scope", body)
	require.NoError(t, err)
	_, err = s.Prepare("scope", body)
	require.ErrorIs(t, err, ErrInFlight)
	require.NoError(t, s.StartAttempt(a, 1))
	require.NoError(t, s.FinishAttempt(a, 1, false, true))
	// Original HTTP can use configured same-account retries. Every real
	// attempt consumes the common budget, including these internal retries.
	require.NoError(t, s.StartAttempt(a, 1))
	require.NoError(t, s.Complete(a, 1, false, true))
	r, err := s.Prepare("scope", []byte(`{ "prompt_cache_key":"conversation1", "input":"hello", "model":"m" }`))
	require.NoError(t, err)
	require.True(t, r.Recovery)
	require.NoError(t, s.StartAttempt(r, 2))
	require.NoError(t, s.Complete(r, 2, false, true))
	_, err = s.Prepare("scope", body)
	require.ErrorIs(t, err, ErrBudget)
	now = now.Add(cfg.RetryTTL + time.Second)
	fresh, err := s.Prepare("scope", body)
	require.NoError(t, err)
	assert.False(t, fresh.Recovery)
	require.NoError(t, s.StartAttempt(fresh, 3))
	s.Cancel(fresh)
}

func TestRecoveryFailedToolsAndIncompleteTerminalDoNotReplay(t *testing.T) {
	s, err := New(DefaultConfig())
	require.NoError(t, err)
	body := []byte(`{"model":"m","input":"please send an email","tools":[{"type":"function","name":"send","parameters":{"type":"object"}}]}`)
	a, err := s.Prepare("scope", body)
	require.NoError(t, err)
	require.NoError(t, s.StartAttempt(a, 1))
	s.Observe(a, []byte(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"c1","name":"send","arguments":"{}"}}`))
	require.NoError(t, s.Complete(a, 1, false, true))
	_, err = s.Prepare("scope", body)
	require.ErrorIs(t, err, ErrUnsafe)
	b, err := s.Prepare("scope", []byte(`{"model":"m","input":"another question"}`))
	require.NoError(t, err)
	require.NoError(t, s.StartAttempt(b, 1))
	s.Observe(b, []byte(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"visible answer"}`))
	s.Observe(b, []byte(`{"type":"response.completed","response":{"id":"bad_complete","status":"completed","output":[]}}`))
	require.NoError(t, s.Complete(b, 1, true, false))
	next, err := s.Prepare("scope", []byte(`{"model":"m","previous_response_id":"bad_complete","input":"continue"}`))
	require.NoError(t, err)
	assert.Equal(t, "unknown_previous_response", next.Reason)
}

func TestRecoveryToolResultReusedWithoutReexecutingCall(t *testing.T) {
	s, err := New(DefaultConfig())
	require.NoError(t, err)
	a, err := s.Prepare("scope", []byte(`{"model":"m","input":"check account"}`))
	require.NoError(t, err)
	require.NoError(t, s.StartAttempt(a, 1))
	s.Observe(a, []byte(`{"type":"response.completed","response":{"id":"tool_response","status":"completed","output":[{"type":"function_call","id":"fc1","call_id":"call1","name":"lookup","arguments":"{}"}]}}`))
	require.NoError(t, s.Complete(a, 1, true, false))
	body := []byte(`{"model":"m","previous_response_id":"tool_response","input":[{"type":"function_call_output","call_id":"call1","output":"already executed: balance 42"}]}`)
	b, err := s.Prepare("scope", body)
	require.NoError(t, err)
	require.Equal(t, "capture_ready", b.Reason)
	require.NoError(t, s.StartAttempt(b, 1))
	require.NoError(t, s.Complete(b, 1, false, true))
	r, err := s.Prepare("scope", body)
	require.NoError(t, err)
	require.True(t, r.Recovery)
	assert.Contains(t, string(r.Body), "already executed: balance 42")
	assert.Len(t, gjson.GetBytes(r.Body, "input").Array(), 3)
}

func TestRecoveryBoundsDedupExpiryAndCrashSafety(t *testing.T) {
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.Path = t.TempDir()
	cfg.Now = func() time.Time { return now }
	cfg.MaxBytes = 12000
	cfg.MaxTurnBytes = 6000
	s, err := New(cfg)
	require.NoError(t, err)
	long := strings.Repeat("important context ", 120)
	b, _ := common.Marshal(map[string]any{"model": "m", "input": long})
	capture(t, s, "scope", b, "r1", "p1", "one", 1)
	first := s.Stats()
	for i := 2; i <= 4; i++ {
		body := fmt.Sprintf(`{"model":"m","previous_response_id":"r%d","input":"next"}`, i-1)
		capture(t, s, "scope", []byte(body), fmt.Sprintf("r%d", i), fmt.Sprintf("p%d", i), "answer", 1)
	}
	assert.Less(t, s.Stats().Bytes, first.Bytes*3, "prior long history must be deduplicated across turns")
	assert.LessOrEqual(t, s.Stats().Bytes, cfg.MaxBytes)
	require.NoError(t, s.Close())
	files, err := filepath.Glob(filepath.Join(cfg.Path, "blobs", "*.gz"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, path := range files {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), long)
	}
	s, err = New(cfg)
	require.NoError(t, err)
	crashBody := []byte(`{"model":"m","input":"uncertain action"}`)
	a, err := s.Prepare("scope", crashBody)
	require.NoError(t, err)
	require.NoError(t, s.StartAttempt(a, 1))
	// Simulate process loss after persisted dispatch, without normal Complete.
	reopened, err := New(cfg)
	require.NoError(t, err)
	_, err = reopened.Prepare("scope", crashBody)
	require.ErrorIs(t, err, ErrUnsafe)
	now = now.Add(25 * time.Hour)
	require.NoError(t, reopened.Prune())
	assert.Zero(t, reopened.Stats().Bytes)
	files, err = filepath.Glob(filepath.Join(cfg.Path, "blobs", "*.gz"))
	require.NoError(t, err)
	assert.Empty(t, files)
	tooBig, err := reopened.Prepare("scope", []byte(`{"input":"`+strings.Repeat("a", cfg.MaxTurnBytes)+`"}`))
	require.NoError(t, err)
	assert.Equal(t, "recovery_request_too_large", tooBig.Reason)
}

func TestRecoveryDeepJSONFailsWithoutMutation(t *testing.T) {
	s, err := New(DefaultConfig())
	require.NoError(t, err)
	body := []byte(`{"input":"hi","metadata":{"deep":` + strings.Repeat("[", 140) + `0` + strings.Repeat("]", 140) + `}}`)
	a, err := s.Prepare("scope", body)
	require.NoError(t, err)
	assert.False(t, a.Reconstructed)
	assert.Equal(t, "invalid_recovery_request", a.Reason)
	assert.Equal(t, body, a.Body)
}

func TestRecoveryRejectsDuplicateKeysAndUnverifiedVisibleOutput(t *testing.T) {
	s, err := New(DefaultConfig())
	require.NoError(t, err)
	for _, body := range []string{`{"input":"one","input":"two"}`, `{"input":"q","metadata":{"key":"one","key":"two"}}`} {
		a, err := s.Prepare("scope", []byte(body))
		require.NoError(t, err)
		assert.Equal(t, "invalid_recovery_request", a.Reason)
		assert.Equal(t, body, string(a.Body))
	}
	for _, event := range []string{`{"type":"response.refusal.delta","delta":"no"}`, `{"type":"response.unrecognized_action"}`, `{"type":"response.output_text.unknown"}`} {
		a, err := s.Prepare("scope", []byte(`{"input":"q"}`))
		require.NoError(t, err)
		require.NoError(t, s.StartAttempt(a, 1))
		s.Observe(a, []byte(event))
		s.Observe(a, completed("untrusted", "private", "answer"))
		require.NoError(t, s.Complete(a, 1, true, false))
		follow, err := s.Prepare("scope", []byte(`{"previous_response_id":"untrusted","input":"continue"}`))
		require.NoError(t, err)
		assert.Equal(t, "unknown_previous_response", follow.Reason)
	}
}

func TestRecoveryOpaqueCollisionFailsClosed(t *testing.T) {
	s, err := New(DefaultConfig())
	require.NoError(t, err)
	capture(t, s, "scope", []byte(`{"input":"branch one"}`), "one", "same opaque", "answer one", 1)
	capture(t, s, "scope", []byte(`{"input":"branch two"}`), "two", "same opaque", "answer two", 1)
	a, err := s.Prepare("scope", []byte(`{"input":[{"type":"reasoning","encrypted_content":"same opaque"},{"role":"user","content":"next"}]}`))
	require.NoError(t, err)
	assert.Equal(t, "conflicting_private_history", a.Reason)
	assert.False(t, a.Reconstructed)
}

func TestRecoveryCapacityCannotResetFailedTurn(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxBytes = 8000
	cfg.MaxTurnBytes = 6000
	s, err := New(cfg)
	require.NoError(t, err)
	body, _ := common.Marshal(map[string]any{"input": strings.Repeat("x", 1500)})
	a, err := s.Prepare("scope", body)
	require.NoError(t, err)
	require.NoError(t, s.StartAttempt(a, 1))
	require.NoError(t, s.Complete(a, 1, false, true))
	for i := range 3 {
		b, _ := common.Marshal(map[string]any{"input": strings.Repeat(fmt.Sprint(i), 1500)})
		a, err := s.Prepare("scope", b)
		require.NoError(t, err)
		require.NoError(t, s.StartAttempt(a, 2))
		s.Observe(a, completed(fmt.Sprint(i), "key"+fmt.Sprint(i), "answer"))
		require.NoError(t, s.Complete(a, 2, true, false))
	}
	a, err = s.Prepare("scope", body)
	if err != nil {
		assert.ErrorIs(t, err, ErrUnsafe)
	} else {
		assert.True(t, a.Recovery, "capacity pressure must never turn a failed request into a fresh request")
		assert.Equal(t, []int{1}, a.Excluded)
	}
	assert.LessOrEqual(t, s.Stats().Bytes, cfg.MaxBytes)

	t.Run("active requests cannot be evicted to admit a retry", func(t *testing.T) {
		cfg.MaxAttempts = 2
		bounded, err := New(cfg)
		require.NoError(t, err)
		failed, err := bounded.Prepare("scope", body)
		require.NoError(t, err)
		require.NoError(t, bounded.StartAttempt(failed, 1))
		require.NoError(t, bounded.Complete(failed, 1, false, true))
		busyBody, _ := common.Marshal(map[string]any{"input": strings.Repeat("y", 2000)})
		busy, err := bounded.Prepare("scope", busyBody)
		require.NoError(t, err)
		require.Equal(t, "capture_ready", busy.Reason)
		_, err = bounded.Prepare("scope", body)
		require.ErrorIs(t, err, ErrCapacity)
		assert.Equal(t, 1, bounded.Stats().Active, "rejected retry must release its reservation")
		assert.LessOrEqual(t, bounded.Stats().Bytes, cfg.MaxBytes)
		bounded.Cancel(busy)
		retry, err := bounded.Prepare("scope", body)
		require.NoError(t, err)
		require.True(t, retry.Recovery)
		require.Equal(t, []int{1}, retry.Excluded)
		require.NoError(t, bounded.StartAttempt(retry, 2))
		require.NoError(t, bounded.Complete(retry, 2, false, true))
		_, err = bounded.Prepare("scope", body)
		require.ErrorIs(t, err, ErrBudget, "capacity rejection must not reset the original attempt")
	})
}

func TestRecoveryCorruptBlobRejectedAndOrphanTempsCleaned(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Path = t.TempDir()
	s, err := New(cfg)
	require.NoError(t, err)
	capture(t, s, "scope", []byte(`{"input":"question"}`), "r", "private", "answer", 1)
	require.NoError(t, s.Close())
	stale := filepath.Join(cfg.Path, ".recovery-interrupted")
	require.NoError(t, os.WriteFile(stale, []byte("partial"), 0600))
	_, err = New(cfg)
	require.NoError(t, err)
	_, err = os.Stat(stale)
	assert.True(t, os.IsNotExist(err))
	files, err := filepath.Glob(filepath.Join(cfg.Path, "blobs", "*.gz"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	original, err := readCompressed(files[0], 1<<20)
	require.NoError(t, err)
	require.NoError(t, writeCompressed(files[0], []byte(strings.Repeat("z", len(original)))))
	_, err = New(cfg)
	assert.Error(t, err)
}

func TestRecoveryAdvisoryMetadataPreservesCheckpointAndRetry(t *testing.T) {
	metadata := []byte(`{"type":"response.metadata","sequence_number":3,"response_id":"r1","metadata":{"openai_chatgpt_moderation_metadata":{"prompt":{"flagged":false},"generation":{},"tool_call":{},"tool_response":{}}}}`)
	redactedMetadata := []byte(`{"type":"[upstream host redacted]","sequence_number":4,"response_id":"r1","metadata":{"openai_chatgpt_moderation_metadata":{"prompt":{"flagged":false},"generation":{},"tool_call":{},"tool_response":{}}}}`)
	require.True(t, IsAdvisoryMetadataEvent(gjson.ParseBytes(redactedMetadata)))
	require.False(t, IsAdvisoryMetadataEvent(gjson.Parse(`{"type":"response.tool_metadata","sequence_number":4,"response_id":"r1","metadata":{}}`)))
	for _, success := range []bool{true, false} {
		t.Run(fmt.Sprintf("success=%v", success), func(t *testing.T) {
			s, err := New(DefaultConfig())
			require.NoError(t, err)
			body := []byte(`{"model":"m","input":"question"}`)
			a, err := s.Prepare("scope", body)
			require.NoError(t, err)
			require.NoError(t, s.StartAttempt(a, 1))
			s.Observe(a, []byte(`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"answer"}`))
			s.Observe(a, metadata)
			s.Observe(a, redactedMetadata)
			if success {
				s.Observe(a, completed("r1", "private1", "answer"))
				require.NoError(t, s.Complete(a, 1, true, false))
				next := []byte(`{"model":"m","previous_response_id":"r1","input":"next question"}`)
				b, err := s.Prepare("scope", next)
				require.NoError(t, err)
				require.Equal(t, "capture_ready", b.Reason)
				require.NoError(t, s.StartAttempt(b, 1))
				require.NoError(t, s.Complete(b, 1, false, true))
				r, err := s.Prepare("scope", next)
				require.NoError(t, err)
				require.True(t, r.Recovery)
				assert.Contains(t, string(r.Body), "answer")
				assert.NotContains(t, string(r.Body), "moderation_metadata")
			} else {
				s.Observe(a, []byte(`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error"}}}`))
				require.NoError(t, s.Complete(a, 1, false, true))
				r, err := s.Prepare("scope", body)
				require.NoError(t, err)
				assert.True(t, r.Recovery)
				assert.Equal(t, []int{1}, r.Excluded)
			}
		})
	}
	for _, event := range []string{
		`{"type":"response.tool_metadata","sequence_number":4,"response_id":"r1","metadata":{}}`,
		`{"type":"response.metadata","metadata":{},"extra":true}`,
		`{"type":"response.metadata","metadata":{},"item":{"type":"function_call"}}`,
		`{"type":"response.metadata","metadata":{},"output":[]}`,
		`{"type":"response.metadata","metadata":{},"response":{}}`,
		`{"type":"response.metadata","metadata":{},"error":{}}`,
		`{"type":"response.metadata","metadata":[],"sequence_number":1}`,
		`{"type":"response.metadata","metadata":{},"metadata":{}}`,
		`{"type":"response.metadata","metadata":{},"sequence_number":1.5}`,
		`{"type":"response.new_action","metadata":{}}`,
	} {
		t.Run(event, func(t *testing.T) {
			s, err := New(DefaultConfig())
			require.NoError(t, err)
			body := []byte(`{"input":"question"}`)
			a, err := s.Prepare("scope", body)
			require.NoError(t, err)
			require.NoError(t, s.StartAttempt(a, 1))
			s.Observe(a, []byte(event))
			require.NoError(t, s.Complete(a, 1, false, true))
			_, err = s.Prepare("scope", body)
			assert.ErrorIs(t, err, ErrUnsafe)
		})
	}
}

func TestRecoveryAdvisoryQueuedEventPreservesCaptureButRejectsActions(t *testing.T) {
	queued := []byte(`{"type":"response.queued","sequence_number":1,"response":{"id":"resp_queue","status":"queued","output":[]}}`)
	require.True(t, IsAdvisoryQueuedEvent(gjson.ParseBytes(queued)))
	malformed := []string{
		`{"type":"response.queued","sequence_number":1,"response":{"id":"resp_queue","status":"queued","output":[{"type":"function_call"}]}}`,
		`{"type":"response.queued","sequence_number":1,"response":{"id":"resp_queue","status":"completed","output":[]}}`,
		`{"type":"response.queued","sequence_number":1,"response":{"id":"resp_queue","status":"queued","output":[]},"item":{"type":"function_call"}}`,
		`{"type":"response.queued","sequence_number":1,"response":{"id":"resp_queue","status":"queued","output":[]},"error":{"code":"bad"}}`,
		`{"type":"response.queued","sequence_number":"1","response":{"id":"resp_queue","status":"queued","output":[]}}`,
		`{"type":"response.queued","sequence_number":1,"sequence_number":2,"response":{"id":"resp_queue","status":"queued","output":[]}}`,
	}
	for _, raw := range malformed {
		require.False(t, IsAdvisoryQueuedEvent(gjson.Parse(raw)))
	}
	store, err := New(DefaultConfig())
	require.NoError(t, err)
	body := []byte(`{"model":"gpt-6-astra","input":[{"role":"user","content":"question"}],"prompt_cache_key":"queued"}`)
	a, err := store.Prepare("user/token/model/group", body)
	require.NoError(t, err)
	require.NoError(t, store.StartAttempt(a, 1))
	store.Observe(a, queued)
	store.Observe(a, completed("resp_queued", "private_queued", "OK"))
	require.NoError(t, store.Complete(a, 1, true, false))
	nextBody := []byte(`{"model":"gpt-6-astra","input":[{"type":"reasoning","id":"reason_resp_queued","encrypted_content":"private_queued"},{"role":"user","content":"next question"}],"prompt_cache_key":"queued"}`)
	next, err := store.Prepare("user/token/model/group", nextBody)
	require.NoError(t, err)
	require.NoError(t, store.StartAttempt(next, 1))
	require.NoError(t, store.FinishAttempt(next, 1, false, true))
	require.NoError(t, store.Complete(next, 1, false, true))
	retry, err := store.Prepare("user/token/model/group", nextBody)
	require.NoError(t, err)
	require.True(t, retry.Recovery)
	require.Contains(t, string(retry.Body), `"text":"OK"`)
}

func TestRecoveryTextAnnotationsPreservedAndUnsafeShapesRejected(t *testing.T) {
	store, err := New(DefaultConfig())
	require.NoError(t, err)
	body := []byte(`{"input":"Find a public reference"}`)
	attempt, err := store.Prepare("scope", body)
	require.NoError(t, err)
	require.NoError(t, store.StartAttempt(attempt, 1))
	terminal := []byte(`{"type":"response.completed","response":{"id":"citation-response","status":"completed","output":[{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"A public reference.","annotations":[{"type":"url_citation","url":"https://example.org/reference","title":"Source","start_index":2,"end_index":18}]}]}]}}`)
	store.Observe(attempt, terminal)
	require.NoError(t, store.Complete(attempt, 1, true, false))
	next := []byte(`{"previous_response_id":"citation-response","input":"Explain the reference"}`)
	failed, err := store.Prepare("scope", next)
	require.NoError(t, err)
	require.Equal(t, "capture_ready", failed.Reason)
	require.NoError(t, store.StartAttempt(failed, 1))
	require.NoError(t, store.Complete(failed, 1, false, true))
	rebuilt, err := store.Prepare("scope", next)
	require.NoError(t, err)
	require.True(t, rebuilt.Recovery)
	assistant := gjson.GetBytes(rebuilt.Body, "input.1")
	assert.Equal(t, "final_answer", assistant.Get("phase").String())
	assert.JSONEq(t, `[{"type":"url_citation","url":"https://example.org/reference","title":"Source","start_index":2,"end_index":18}]`, assistant.Get("content.0.annotations").Raw)
	store.Cancel(rebuilt)
	for _, tc := range []struct{ name, body, diagnostic string }{
		{"unknown type", `{"input":[{"type":"secret-user-chosen-type","payload":"sensitive"}]}`, "item_type"},
		{"unknown content", `{"input":[{"role":"user","content":[{"type":"secret-content-type","text":"sensitive"}]}]}`, "content_type"},
		{"malformed annotation", `{"input":[{"role":"assistant","content":[{"type":"output_text","text":"a","annotations":[{"type":"url_citation","url":"https://example.org","title":"a","start_index":0,"end_index":1,"vendor_action":"secret"}]}]}]}`, "text_annotations"},
		{"unsupported annotation", `{"input":[{"role":"assistant","content":[{"type":"output_text","text":"a","annotations":[{"type":"vendor_citation"}]}]}]}`, "text_annotations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := store.Prepare("scope", []byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, "unsupported_recovery_item", a.Reason)
			assert.Equal(t, tc.diagnostic, a.Diagnostic)
			assert.Equal(t, tc.body, string(a.Body))
			assert.False(t, a.Reconstructed)
		})
	}
}

func TestRecoveryTrustedProactiveReconstructionAndIdentityBoundaries(t *testing.T) {
	identities := map[int]string{1: strings.Repeat("a", 64), 2: strings.Repeat("b", 64)}
	cfg := DefaultConfig()
	cfg.Path = t.TempDir()
	cfg.ProducerIdentity = func(id int) (string, bool) { identity, ok := identities[id]; return identity, ok }
	store, err := New(cfg)
	require.NoError(t, err)
	capture(t, store, "scope", []byte(`{"input":"Remember blue"}`), "trusted-1", "cipher-1", "Remembered blue", 1)
	require.NoError(t, store.Close())
	store, err = New(cfg)
	require.NoError(t, err)
	body := []byte(`{"input":[{"type":"reasoning","id":"reason_trusted-1","encrypted_content":"cipher-1"},{"role":"user","content":"What color?"}]}`)
	attempt, err := store.Prepare("scope", body)
	require.NoError(t, err)
	migrated, err := store.Reconstruct(attempt)
	require.NoError(t, err)
	require.True(t, migrated)
	assert.True(t, attempt.HealthyOnly)
	assert.NotContains(t, string(attempt.Body), "cipher-1")
	assert.Contains(t, string(attempt.Body), "Remember blue")
	assert.Contains(t, string(attempt.Body), "Remembered blue")
	assert.Contains(t, string(attempt.Body), "What color?")
	// A new output is captured only after successful completion on the winner.
	require.NoError(t, store.StartAttempt(attempt, 2, identities[2]))
	store.Observe(attempt, completed("trusted-2", "cipher-2", "Blue"))
	require.NoError(t, store.Complete(attempt, 2, true, false))
	mixed := []byte(`{"input":[{"type":"reasoning","id":"reason_trusted-1","encrypted_content":"cipher-1"},{"type":"reasoning","id":"reason_trusted-2","encrypted_content":"cipher-2"},{"role":"user","content":"Continue"}]}`)
	continuation, err := store.Prepare("scope", mixed)
	require.NoError(t, err)
	assert.True(t, continuation.Reconstructed)
	assert.Equal(t, 2, continuation.PreferredChannel)
	store.Cancel(continuation)
	// Unknown, mismatched scope and incomplete tool histories never migrate.
	for _, tc := range []struct {
		name, scope string
		body        []byte
	}{
		{"unknown", "scope", []byte(`{"input":[{"type":"reasoning","encrypted_content":"unknown"}]}`)},
		{"other scope", "other", body},
		{"tool result missing", "scope", []byte(`{"previous_response_id":"trusted-1","input":[{"type":"function_call","call_id":"pending","name":"send","arguments":"{}"}]}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := store.Prepare(tc.scope, tc.body)
			require.NoError(t, err)
			rebuilt, err := store.Reconstruct(a)
			require.NoError(t, err)
			assert.False(t, rebuilt)
			assert.Equal(t, tc.body, a.Body)
		})
	}
	identities[1] = strings.Repeat("c", 64)
	changed, err := store.Prepare("scope", body)
	require.NoError(t, err)
	assert.Equal(t, "recovery_producer_identity_changed", changed.Reason)
	assert.Equal(t, body, changed.Body)
	// A legacy checkpoint remains usable by its original account but cannot
	// prove the stronger credential guarantee required for proactive migration.
	identities[1] = strings.Repeat("a", 64)
	for key, cp := range store.state.Checkpoints {
		cp.Identity = ""
		store.state.Checkpoints[key] = cp
	}
	legacy, err := store.Prepare("scope", body)
	require.NoError(t, err)
	require.Equal(t, "capture_ready", legacy.Reason)
	rebuiltLegacy, err := store.Reconstruct(legacy)
	require.NoError(t, err)
	assert.False(t, rebuiltLegacy)
	assert.Equal(t, body, legacy.Body)
	store.Cancel(legacy)
}

func TestRecoveryBoundedCaptureAndChunkIntegrity(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxTurnBytes = 1 << 20
	store, err := New(cfg)
	require.NoError(t, err)
	tooLarge, err := store.Prepare("scope", []byte(strings.Repeat("x", cfg.MaxTurnBytes+1)))
	require.NoError(t, err)
	assert.Equal(t, "recovery_request_too_large", tooLarge.Reason)
	assert.Empty(t, tooLarge.Body, "oversized capture must not retain another full body copy")
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprint("mismatch=", mismatch), func(t *testing.T) {
			a, err := store.Prepare("scope", []byte(fmt.Sprintf(`{"input":"chunk case %t"}`, mismatch)))
			require.NoError(t, err)
			require.NoError(t, store.StartAttempt(a, 1))
			for range 4096 {
				store.Observe(a, []byte(`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"hello "}`))
			}
			text := strings.Repeat("hello ", 4096)
			if mismatch {
				text += "bad"
			}
			id := fmt.Sprint("chunk-", mismatch)
			store.Observe(a, completed(id, "opaque-"+id, text))
			require.NoError(t, store.Complete(a, 1, true, false))
			next, err := store.Prepare("scope", []byte(fmt.Sprintf(`{"previous_response_id":%q,"input":"next"}`, id)))
			require.NoError(t, err)
			if mismatch {
				assert.Equal(t, "unknown_previous_response", next.Reason)
			} else {
				assert.Equal(t, "capture_ready", next.Reason)
			}
			store.Cancel(next)
		})
	}
}

func TestRecoveryProducerRotationAfterPreparationRejectsAttempt(t *testing.T) {
	identity := strings.Repeat("a", 64)
	cfg := DefaultConfig()
	cfg.ProducerIdentity = func(id int) (string, bool) { return identity, id == 1 || id == 2 }
	store, err := New(cfg)
	require.NoError(t, err)
	capture(t, store, "scope", []byte(`{"input":"remember"}`), "original", "cipher", "answer", 1)
	next, err := store.Prepare("scope", []byte(`{"previous_response_id":"original","input":"next"}`))
	require.NoError(t, err)
	rebuilt, err := store.Reconstruct(next)
	require.NoError(t, err)
	require.True(t, rebuilt)
	identity = strings.Repeat("b", 64)
	require.ErrorIs(t, store.StartAttempt(next, 2, strings.Repeat("a", 64)), ErrUnsafe)
	assert.Equal(t, 0, store.state.Turns[next.key].Attempts, "rejected attempts must not spend budget")
	store.Cancel(next)
}

func TestRecoveryRecordsSelectedIdentityWithoutRelabeling(t *testing.T) {
	original, rotated := strings.Repeat("a", 64), strings.Repeat("b", 64)
	current := original
	cfg := DefaultConfig()
	cfg.ProducerIdentity = func(id int) (string, bool) { return current, id == 1 }
	store, err := New(cfg)
	require.NoError(t, err)
	a, err := store.Prepare("scope", []byte(`{"input":"first"}`))
	require.NoError(t, err)
	// Credentials were selected before an administrative rotation. Reject that
	// stale lease without recording a new attempt or a new producer identity.
	current = rotated
	require.ErrorIs(t, store.StartAttempt(a, 1, original), ErrUnsafe)
	assert.Zero(t, store.state.Turns[a.key].Attempts)
	require.ErrorIs(t, store.StartAttempt(a, 1), ErrIdentityUnavailable)
	current = original
	require.NoError(t, store.StartAttempt(a, 1, original))
	current = rotated // after start, the already selected request still uses old key
	store.Observe(a, completed("selected-identity", "opaque-selected", "answer"))
	require.NoError(t, store.Complete(a, 1, true, false))
	cp := store.state.Checkpoints[hash(hash("scope"), "response:selected-identity")]
	assert.Equal(t, original, cp.Identity)
	next, err := store.Prepare("scope", []byte(`{"previous_response_id":"selected-identity","input":"next"}`))
	require.NoError(t, err)
	assert.Equal(t, "recovery_producer_identity_changed", next.Reason)
}

func TestMigrationFallbackRebuildsContextWithoutPrivateState(t *testing.T) {
	for _, tc := range []struct{ name, tail, keep string }{
		{"unknown metadata", `{"type":"vendor_context","metadata":{"revision":1}}`, "current question"},
		{"unknown encrypted item", `{"type":"vendor_state","encrypted_content":"SECRET_CIPHER","signature":"SECRET_SIGNATURE"}`, "current question"},
		{"unknown visible wrapper", `{"type":"vendor_message","role":"assistant","content":"visible answer","encrypted_content":"SECRET_CIPHER"}`, "visible answer"},
		{"unfinished hosted history", `{"type":"vendor_action","status":"in_progress","action":{"name":"send","arguments":"historical argument"},"encrypted_content":"SECRET_CIPHER"}`, "historical argument"},
		{"orphan current output", `{"type":"function_call_output","call_id":"missing","output":"actual tool result"}`, "actual tool result"},
		{"pending client call", `{"type":"function_call","call_id":"pending","name":"read","arguments":"historical argument"}`, "historical argument"},
		{"current attachment reference", `{"role":"user","content":[{"type":"input_text","text":"inspect attachment"},{"type":"input_file","file_id":"SECRET_FILE"}]}`, "inspect attachment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"previous_response_id":"SECRET_RESPONSE","conversation":"SECRET_CONVERSATION","input":[{"type":"reasoning","encrypted_content":"SECRET_OLD"},{"role":"developer","content":"keep constraint"},{"role":"user","content":"current question"},` + tc.tail + `]}`)
			before := string(body)
			got, _, _, reason := MigrationInput(body, 1<<20)
			require.Empty(t, reason)
			assert.Equal(t, before, string(body))
			assert.Contains(t, string(got), tc.keep)
			assert.Contains(t, string(got), "keep constraint")
			assert.NotContains(t, string(got), "SECRET_")
			var history []common.RawMessage
			require.NoError(t, common.Unmarshal([]byte(gjson.GetBytes(got, "input").Raw), &history))
			assert.True(t, completeToolHistory(history))
			for _, item := range gjson.GetBytes(got, "input").Array() {
				assert.Equal(t, "message", item.Get("type").String(), "unknown and unpaired records must not be forwarded as executable protocol items")
			}
		})
	}
}

func TestMigrationInputAvailabilityAndCurrentInput(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantReason string
		removed                bool
	}{
		{"declared search", `{"model":"m","tools":[{"type":"web_search"}],"instructions":"keep rules","input":[{"type":"reasoning","encrypted_content":"old"},{"role":"user","content":"current question"}]}`, "", true},
		{"unknown completed history", `{"input":[{"type":"old_provider_item","status":"completed"},{"type":"compaction_summary","encrypted_content":"old"},{"role":"user","content":"current question"}]}`, "", true},
		{"mixed private history", `{"previous_response_id":"old","input":[{"type":"reasoning","id":"from_a","encrypted_content":"a"},{"type":"reasoning","id":"from_b","encrypted_content":"b"},{"role":"user","content":"current question"}]}`, "", true},
		{"orphan old result", `{"input":[{"type":"function_call_output","call_id":"orphan","output":"old result"},{"role":"user","content":"current question"}]}`, "", true},
		{"essential resource", `{"input":[{"role":"user","content":[{"type":"input_text","text":"current question"},{"type":"input_file","file_id":"owned_by_a"}]}]}`, "", true},
		{"no current input", `{"input":[{"type":"reasoning","encrypted_content":"old"}]}`, "current_input_unavailable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(tc.body)
			before := string(body)
			got, removed, _, reason := MigrationInput(body, 1<<20)
			require.Equal(t, tc.wantReason, reason)
			assert.Equal(t, before, string(body), "canonical input is immutable")
			if reason == "" {
				assert.Contains(t, string(got), "current question")
				assert.NotContains(t, string(got), "encrypted_content")
				assert.NotContains(t, string(got), "previous_response_id")
				if tc.name == "declared search" {
					assert.Contains(t, string(got), "web_search")
					assert.Contains(t, string(got), "keep rules")
				}
			}
			if tc.removed {
				assert.Positive(t, removed)
			}
		})
	}
}

func TestMigrationFallbackPreservesPortableToolsAndRemovesNestedState(t *testing.T) {
	body := []byte(`{"store":false,"temperature":0,"max_output_tokens":123,"previous_response_id":"SECRET_RESPONSE","tools":[{"type":"namespace","name":"functions","tools":[{"type":"function","name":"read","parameters":{"type":"object","properties":{"signature":{"type":"string"},"file_id":{"type":"string"}}}}]},{"type":"file_search","vector_store_ids":["SECRET_VECTOR"]},{"type":"code_interpreter","container":"SECRET_CONTAINER"}],"tool_choice":"required","input":[{"role":"developer","content":"keep constraint","vendor_state":{"encrypted_content":"SECRET_NESTED"}},{"role":"user","content":[{"type":"input_text","text":"current question"},{"type":"input_image","image_url":"data:image/png;base64,INLINE","encrypted_content":"SECRET_IMAGE"}]},{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}","signature":"SECRET_SIG"},{"type":"function_call_output","call_id":"call_1","output":[{"type":"input_text","text":"saved result"}],"encrypted_content":"SECRET_OUTPUT"},{"type":"encrypted_vendor_context","value":"SECRET_TYPED"}]}`)
	got, _, _, reason := MigrationInput(body, 1<<20)
	require.Empty(t, reason)
	assert.NotContains(t, string(got), "SECRET_")
	assert.Contains(t, string(got), "INLINE")
	assert.Contains(t, string(got), "saved result")
	assert.True(t, gjson.GetBytes(got, "tools.0.tools.0.parameters.properties.signature").Exists())
	assert.True(t, gjson.GetBytes(got, "tools.0.tools.0.parameters.properties.file_id").Exists())
	assert.Equal(t, "auto", gjson.GetBytes(got, "tools.1.container.type").String())
	assert.Equal(t, "auto", gjson.GetBytes(got, "tool_choice").String())
	assert.True(t, gjson.GetBytes(got, "store").Exists())
	assert.False(t, gjson.GetBytes(got, "store").Bool())
	assert.True(t, gjson.GetBytes(got, "temperature").Exists())
	assert.Zero(t, gjson.GetBytes(got, "temperature").Int())
	assert.Equal(t, int64(123), gjson.GetBytes(got, "max_output_tokens").Int())
	assert.Equal(t, "function_call", gjson.GetBytes(got, "input.2.type").String())
	assert.Equal(t, "function_call_output", gjson.GetBytes(got, "input.3.type").String())
	var history []common.RawMessage
	require.NoError(t, common.Unmarshal([]byte(gjson.GetBytes(got, "input").Raw), &history))
	assert.True(t, completeToolHistory(history))
	second, _, _, reason := MigrationInput(got, 1<<20)
	require.Empty(t, reason)
	assert.JSONEq(t, string(got), string(second), "fallback context must be stable across attempts")
}

func TestMigrationFallbackSizeLimitKeepsCurrentToolResults(t *testing.T) {
	body := []byte(`{"input":[{"role":"assistant","content":"` + strings.Repeat("old history ", 200) + `"},{"role":"developer","content":"keep rule"},{"role":"user","content":"current question"},{"type":"function_call","call_id":"c","name":"read","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"CURRENT_RESULT"}]}`)
	got, _, level, reason := MigrationInput(body, 1000)
	require.Empty(t, reason)
	assert.Equal(t, 3, level)
	assert.NotContains(t, string(got), "old history")
	assert.Contains(t, string(got), "CURRENT_RESULT")
	assert.Contains(t, string(got), "keep rule")
	assert.Contains(t, string(got), "current question")
}

func TestMigrationFallbackRepairsToolConfigurationAndResultShapes(t *testing.T) {
	body := []byte(`{"tools":[],"tool_choice":{"type":"file_search"},"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"file_search","vector_store_ids":["SECRET_VECTOR"]}]},{"role":"user","content":"continue"},{"type":"function_call","name":"read","call_id":"c","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":{"visible_result":"retained","encrypted_content":"SECRET_RESULT"}}]}`)
	got, _, _, reason := MigrationInput(body, 1<<20)
	require.Empty(t, reason)
	assert.Equal(t, "auto", gjson.GetBytes(got, "tool_choice").String())
	assert.Equal(t, "[]", gjson.GetBytes(got, "tools").Raw)
	assert.NotContains(t, string(got), "SECRET_")
	assert.Equal(t, gjson.String, gjson.GetBytes(got, "input.2.output").Type)
	assert.Contains(t, gjson.GetBytes(got, "input.2.output").String(), "retained")
	second, _, _, reason := MigrationInput(got, 1<<20)
	require.Empty(t, reason)
	assert.JSONEq(t, string(got), string(second))
}

func TestMigrationLedgerPersistsBudgetWithoutInventingCheckpoint(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Path = t.TempDir()
	cfg.MaxAttempts = 2
	store, err := New(cfg)
	require.NoError(t, err)
	body := []byte(`{"tools":[{"type":"web_search"}],"input":[{"role":"user","content":"current"}]}`)
	a, err := store.Prepare("tenant-a", body)
	require.NoError(t, err)
	require.NoError(t, store.EnableMigration(a))
	require.NoError(t, store.StartAttempt(a, 1))
	require.NoError(t, store.FinishAttempt(a, 1, false, true))
	require.NoError(t, store.Complete(a, 1, false, true))
	require.NoError(t, store.Close())
	store, err = New(cfg)
	require.NoError(t, err)
	defer store.Close()
	a, err = store.Prepare("tenant-a", body)
	require.NoError(t, err)
	require.True(t, a.Migration)
	require.Equal(t, []int{1}, a.Excluded)
	require.NoError(t, store.StartAttempt(a, 2))
	require.NoError(t, store.FinishAttempt(a, 2, false, true))
	assert.ErrorIs(t, store.StartAttempt(a, 3), ErrBudget)
	require.NoError(t, store.Complete(a, 2, false, true))
	_, err = store.Prepare("tenant-a", body)
	assert.ErrorIs(t, err, ErrBudget)
	assert.Empty(t, store.state.Checkpoints)
	other, err := store.Prepare("tenant-b", body)
	require.NoError(t, err)
	require.NoError(t, store.EnableMigration(other))
	store.Cancel(other)
}

func TestCacheRetryHistorySurvivesRestartWithoutResettingTotal(t *testing.T) {
	now := time.Now()
	cfg := DefaultConfig()
	cfg.Path = t.TempDir()
	cfg.MaxAttempts = 15
	cfg.Now = func() time.Time { return now }
	s, err := New(cfg)
	require.NoError(t, err)
	body := []byte(`{"input":"q","tools":[{"type":"web_search"}]}`)
	a, err := s.Prepare("scope", body)
	require.NoError(t, err)
	require.NoError(t, s.EnableMigration(a))
	for range 5 {
		require.NoError(t, s.StartAttempt(a, 1))
		require.NoError(t, s.FinishAttempt(a, 1, false, true))
	}
	require.NoError(t, s.StartAttempt(a, 2))
	require.NoError(t, s.FinishAttempt(a, 2, false, true))
	require.NoError(t, s.Complete(a, 2, false, true))
	require.NoError(t, s.Close())
	now = now.Add(80 * time.Second)
	s, err = New(cfg)
	require.NoError(t, err)
	defer s.Close()
	a, err = s.Prepare("scope", body)
	require.NoError(t, err)
	started, counts, lastChannel, switches := s.RetryHistory(a)
	assert.Equal(t, 2, lastChannel)
	assert.Equal(t, 1, switches)
	assert.Equal(t, 80*time.Second, now.Sub(started))
	assert.Equal(t, map[int]int{1: 5, 2: 1}, counts)
	assert.Equal(t, 6, s.state.Turns[a.key].Attempts)
	require.NoError(t, s.StartAttempt(a, 3))
	require.NoError(t, s.FinishAttempt(a, 3, false, true))
	assert.ErrorIs(t, s.StartAttempt(a, 4), ErrBudget, "switch count cannot reset across downstream retry")
	now = started.Add(301 * time.Second)
	assert.ErrorIs(t, s.StartAttempt(a, 5), ErrBudget)
}

func TestLargeLedgerRestartScopeAndBudget(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Path = t.TempDir()
	cfg.MaxAttempts = 2
	store, err := New(cfg)
	require.NoError(t, err)
	a, err := store.PrepareLarge("tenant-a", strings.Repeat("a", 64))
	require.NoError(t, err)
	_, err = store.PrepareLarge("tenant-a", strings.Repeat("a", 64))
	require.ErrorIs(t, err, ErrInFlight)
	require.NoError(t, store.StartAttempt(a, 1))
	require.NoError(t, store.Complete(a, 1, false, true))
	require.NoError(t, store.Close())
	store, err = New(cfg)
	require.NoError(t, err)
	defer store.Close()
	a, err = store.PrepareLarge("tenant-a", strings.Repeat("a", 64))
	require.NoError(t, err)
	require.True(t, a.Recovery)
	assert.Equal(t, []int{1}, a.Excluded)
	assert.Error(t, store.StartAttempt(a, 1))
	require.NoError(t, store.StartAttempt(a, 2))
	require.NoError(t, store.Complete(a, 2, false, true))
	_, err = store.PrepareLarge("tenant-a", strings.Repeat("a", 64))
	require.ErrorIs(t, err, ErrBudget)
	other, err := store.PrepareLarge("tenant-b", strings.Repeat("a", 64))
	require.NoError(t, err)
	store.Cancel(other)
}

func TestMigrationCurrentQuestionKeepsInstructionsAndToolDependencies(t *testing.T) {
	body := []byte(`{"instructions":"top-level rule","temperature":0,"input":[{"role":"system","content":"system rule"},{"role":"developer","content":"developer rule"},{"role":"user","content":"old"},{"role":"assistant","content":"old answer"},{"role":"user","content":"current"},{"type":"function_call","call_id":"c","name":"read","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"saved result"}]}`)
	got, removed, ok := CurrentQuestionInput(body)
	require.True(t, ok)
	assert.Equal(t, 2, removed)
	for _, value := range []string{"top-level rule", "system rule", "developer rule", "current", "saved result"} {
		assert.Contains(t, string(got), value)
	}
	assert.NotContains(t, string(got), "old answer")
	assert.True(t, gjson.GetBytes(got, "temperature").Exists())
	assert.Zero(t, gjson.GetBytes(got, "temperature").Int())
}

func TestMigrationOversizedHistoryRetainsAttemptLedger(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxTurnBytes = 64
	cfg.MaxAttempts = 2
	store, err := New(cfg)
	require.NoError(t, err)
	defer store.Close()
	body := []byte(`{"input":[{"role":"assistant","content":"` + strings.Repeat("old", 100) + `"},{"role":"user","content":"current"}]}`)
	a, err := store.Prepare("tenant", body)
	require.NoError(t, err)
	assert.Equal(t, "recovery_request_too_large", a.Reason)
	require.NoError(t, store.EnableMigration(a))
	require.NoError(t, store.StartAttempt(a, 1))
	require.NoError(t, store.FinishAttempt(a, 1, false, true))
	require.NoError(t, store.Complete(a, 1, false, true))
	a, err = store.Prepare("tenant", body)
	require.NoError(t, err)
	require.NoError(t, store.EnableMigration(a))
	require.NoError(t, store.StartAttempt(a, 2))
	assert.ErrorIs(t, store.StartAttempt(a, 3), ErrBudget)
	store.Cancel(a)
}

func TestNativeAdditionalToolsPreservedAcrossMigration(t *testing.T) {
	body := []byte(`{"model":"m","input":[{"type":"additional_tools","id":"native-declarations","role":"developer","tools":[{"type":"namespace","name":"functions","description":"client tools","tools":[{"type":"function","name":"read","parameters":{"type":"object","properties":{}}},{"type":"custom","name":"patch","format":{"type":"text"}}]}]},{"type":"message","role":"developer","content":[{"type":"input_text","text":"preserve developer constraint"}]},{"type":"reasoning","encrypted_content":"old-private"},{"type":"custom_tool_call","call_id":"c1","name":"patch","input":"old arguments"},{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"saved result"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"current question"}]}],"stream":true,"store":false}`)
	before := string(body)
	require.True(t, ReadOnlyTools(gjson.ParseBytes(body)))
	got, removed, _, reason := MigrationInput(body, 1<<20)
	require.Empty(t, reason)
	assert.Positive(t, removed)
	assert.Equal(t, before, string(body))
	assert.JSONEq(t, gjson.GetBytes(body, "input.0.tools").Raw, gjson.GetBytes(got, "input.0.tools").Raw)
	assert.Equal(t, "additional_tools", gjson.GetBytes(got, "input.0.type").String())
	assert.NotContains(t, string(got), "old-private")
	for _, v := range []string{"preserve developer constraint", "saved result", "current question", "old arguments"} {
		assert.Contains(t, string(got), v)
	}
	root := gjson.Parse(`{"input":[{"type":"additional_tools","tools":[{"type":"namespace","name":"hosted","tools":[{"type":"computer_use_preview"}]}]}]}`)
	assert.False(t, ReadOnlyTools(root), "nested hosted write capabilities remain distinct from client functions")
	withQuestion := []byte(`{"input":[{"type":"additional_tools","role":"developer","vendor_extension":{"version":3},"tools":[{"type":"namespace","name":"hosted","tools":[{"type":"computer_use_preview"}]}]},{"role":"user","content":"current question"}]}`)
	got, _, _, reason = MigrationInput(withQuestion, 1<<20)
	require.Empty(t, reason, "declaring a capability cannot block an unexecuted request's first placement")
	assert.JSONEq(t, gjson.GetBytes(withQuestion, "input.0.tools").Raw, gjson.GetBytes(got, "input.0.tools").Raw)
	assert.False(t, gjson.GetBytes(got, "input.0.vendor_extension").Exists(), "migration keeps tool declarations, not provider wrapper extensions")
}

func TestMigrationInputNormalizesUnknownCurrentItems(t *testing.T) {
	body := []byte(`{"input":[{"type":"vendor_instruction","role":"developer","content":"keep rule","vendor_extension":{"encrypted_content":"SECRET"}},{"type":"vendor_question","role":"user","content":[{"type":"future_text","text":"keep question"}]},{"type":"vendor_answer","role":"assistant","content":"keep answer"}]}`)
	got, _, _, reason := MigrationInput(body, 1<<20)
	require.Empty(t, reason)
	for i, expected := range []struct{ role, text string }{{"developer", "keep rule"}, {"user", "keep question"}, {"assistant", "keep answer"}} {
		item := gjson.GetBytes(got, "input").Array()[i]
		assert.Equal(t, "message", item.Get("type").String())
		assert.Equal(t, expected.role, item.Get("role").String())
		assert.Equal(t, expected.text, item.Get("content.0.text").String())
	}
	assert.NotContains(t, string(got), "SECRET")
}

func TestRepairUnsupportedHistoryInputNormalizesRecordsAndKeepsConstraints(t *testing.T) {
	body := []byte(`{"input":[{"type":"vendor_old_action","status":"completed","action":{"name":"old"}},{"type":"vendor_instruction","role":"developer","content":{"opaque":"effective instruction"}},{"type":"vendor_question","role":"user","content":[{"type":"input_text","text":"keep question"}]},{"type":"vendor_current_action","status":"in_progress","action":{"name":"send"}}]}`)
	repaired, _, ok := RepairUnsupportedHistoryInput(body)
	require.True(t, ok)
	assert.Contains(t, string(repaired), "effective instruction")
	assert.Contains(t, string(repaired), "keep question")
	assert.Contains(t, string(repaired), "in_progress")
	for _, item := range gjson.GetBytes(repaired, "input").Array() {
		assert.Equal(t, "message", item.Get("type").String())
		assert.False(t, item.Get("action").Exists())
	}
	_, _, again := RepairUnsupportedHistoryInput(repaired)
	assert.False(t, again, "repair must converge instead of repeatedly consuming attempts")
}

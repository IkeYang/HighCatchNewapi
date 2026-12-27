package controller

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/tidwall/gjson"
)

var schedulerProbeWorkerOnce sync.Once

type boundedSchedulerProbeBody struct {
	io.Reader
	io.Closer
}

func StartChannelSchedulerProbeWorker(ctx context.Context) {
	if os.Getenv("HC_V7_DISABLE_PROBES") == "true" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	schedulerProbeWorkerOnce.Do(func() {
		go runChannelHealthObservationWorker(ctx)
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					runChannelSchedulerRecoveryProbe(ctx)
				}
			}
		}()
	})
}

func runChannelSchedulerRecoveryProbe(parent context.Context) {
	task, err := service.ClaimChannelSchedulerRecoveryProbe()
	if err != nil || task == nil {
		return
	}
	started := time.Now()
	result := channelscheduler.RecoveryProbeResult{Canceled: true, Reason: "probe_canceled"}
	defer func() {
		if recover() != nil {
			result.Success, result.Canceled, result.Reason = false, false, "probe_internal_error"
		}
		result.LatencyMS = time.Since(started).Milliseconds()
		service.CompleteChannelSchedulerRecoveryProbe(*task, result)
	}()
	probeTimeout := time.Duration(service.ChannelSchedulerFirstEventTimeoutSeconds()) * time.Second
	if probeTimeout <= 0 {
		probeTimeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, probeTimeout)
	defer cancel()
	channel, err := service.LoadChannelSchedulerProbeTarget(*task)
	if err != nil {
		return
	}
	endpoint := ""
	switch task.RequestPath {
	case "/v1/responses":
		endpoint = string(constant.EndpointTypeOpenAIResponse)
	case "/v1/chat/completions":
		endpoint = string(constant.EndpointTypeOpenAI)
	case "/v1/messages":
		endpoint = string(constant.EndpointTypeAnthropic)
	case "":
		// Old records retain the existing channel test's protocol detection.
	default:
		result.Canceled, result.Reason = false, "probe_protocol_unsupported"
		return
	}
	// Match the main site's automatic account test for ordinary OpenAI
	// models. Historical user traffic may have recorded /v1/responses, but
	// gpt-6-astra and other non-Codex models are tested through chat
	// completions when the operator selects the normal request mode.
	if endpoint == string(constant.EndpointTypeOpenAIResponse) &&
		!strings.Contains(strings.ToLower(task.Model), "codex") {
		endpoint = ""
	}
	monitorDone := make(chan struct{})
	stopMonitor := make(chan struct{})
	go func() {
		defer close(monitorDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopMonitor:
				return
			case <-ticker.C:
				if fresh, err := service.LoadChannelSchedulerProbeTarget(*task); err != nil || !schedulerProbeTargetUnchanged(channel, fresh) {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { close(stopMonitor); <-monitorDone }()
	// Match the main site's account test: use a normal response request and
	// accept any non-empty response before the 60-second deadline.
	tested := testChannel(ctx, channel, 0, task.Model, endpoint, false, channelTestOptions{
		probeCategory: task.Kind, recoveryProbe: true, group: task.Group,
		configureProbe: func(request dto.Request) error {
			request.SetModelName(task.ProbeModel)
			return configureSchedulerProbeRequest(request)
		},
		beforeDispatch: func() error {
			fresh, err := service.LoadChannelSchedulerProbeTarget(*task)
			if err != nil || !schedulerProbeTargetUnchanged(channel, fresh) {
				return errors.New("recovery probe target configuration changed")
			}
			return nil
		},
	})
	if errors.Is(tested.localErr, service.ErrProbeDeferred) {
		result.Reason = "deferred_budget"
		result.Canceled = false
		return
	}
	result.Canceled = errors.Is(ctx.Err(), context.Canceled)
	if ctx.Err() != nil || time.Since(started) > probeTimeout {
		result.Reason = "probe_timeout"
		if result.Canceled {
			result.Reason = "probe_canceled"
		}
		return
	}
	if tested.localErr != nil || tested.newAPIError != nil || tested.relayInfo == nil {
		result.Reason = "probe_upstream_failure"
		return
	}
	if len(bytes.TrimSpace(tested.responseBody)) == 0 {
		result.Reason = "probe_empty_response"
		return
	}
	if fresh, err := service.LoadChannelSchedulerProbeTarget(*task); err != nil || !schedulerProbeTargetUnchanged(channel, fresh) {
		result.Canceled, result.Reason = true, "probe_target_changed"
		return
	}
	result.Success, result.Reason = true, "probe_responded"
	if usage := tested.usage; usage != nil && !tested.relayInfo.PerformanceInputTokensEstimated && !common.GetContextKeyBool(tested.context, constant.ContextKeyLocalCountTokens) {
		input := int64(min(math.MaxInt32, max(0, usage.PromptTokens, usage.InputTokens)))
		cached := int64(min(math.MaxInt32, max(0, usage.PromptTokensDetails.CachedTokens, usage.PromptCacheHitTokens)))
		if usage.InputTokensDetails != nil {
			cached = max(cached, int64(min(math.MaxInt32, max(0, usage.InputTokensDetails.CachedTokens))))
		}
		if usage.UsageSemantic == "anthropic" || endpoint == string(constant.EndpointTypeAnthropic) && usage.UsageSemantic == "" {
			input = min(int64(math.MaxInt32), input+cached+int64(min(math.MaxInt32, usage.PromptTokensDetails.CacheCreationTokensTotal())))
		}
		result.InputTokens, result.CacheReadTokens = input, min(input, cached)
		result.OutputTokens = int64(min(math.MaxInt32, max(0, usage.CompletionTokens, usage.OutputTokens)))
	}
}

func schedulerProbeTargetUnchanged(before, current *model.Channel) bool {
	return before != nil && current != nil && before.Type == current.Type && before.Models == current.Models && before.Group == current.Group && before.Other == current.Other && before.OtherSettings == current.OtherSettings && before.GetModelMapping() == current.GetModelMapping() && reflect.DeepEqual(before.GetSetting(), current.GetSetting()) && reflect.DeepEqual(before.GetHeaderOverride(), current.GetHeaderOverride())
}

// Reuse protocol DTOs and channel mapping, with a bounded synthetic request.
// The request is newly created and never inherits a customer's conversation.
func configureSchedulerProbeRequest(request dto.Request) error {
	switch req := request.(type) {
	case *dto.GeneralOpenAIRequest:
		req.Messages = []dto.Message{{Role: "user", Content: "Hi"}}
		req.MaxTokens, req.MaxCompletionTokens = common.GetPointer(uint(32)), nil
		req.Tools, req.Functions, req.ToolChoice = nil, nil, nil
		req.ReasoningEffort = "low"
	case *dto.OpenAIResponsesRequest:
		req.Input = []byte(`[{"role":"user","content":"Hi"}]`)
		req.MaxOutputTokens = common.GetPointer(uint(32))
		req.Tools, req.PreviousResponseID = nil, ""
		req.Reasoning = &dto.Reasoning{Effort: "low"}
	case *dto.ClaudeRequest:
		req.Messages = []dto.ClaudeMessage{{Role: "user", Content: "Hi"}}
		req.MaxTokens = common.GetPointer(uint(32))
		req.Tools, req.Thinking = nil, nil
	case *dto.GeminiChatRequest:
		req.Contents = []dto.GeminiChatContent{{Role: "user", Parts: []dto.GeminiPart{{Text: "Hi"}}}}
		req.GenerationConfig.MaxOutputTokens = common.GetPointer(uint(32))
	default:
		return errors.New("recovery probe requires a text generation protocol")
	}
	return nil
}

// A protocol event or HTTP 200 alone is insufficient. Require actual text and
// an explicit normal terminal marker; reasoning/tool/usage-only output fails.
func schedulerProbeHasCompletedText(body []byte) bool {
	text, terminal, failed := false, false, false
	inspect := func(payload []byte) {
		if bytes.Equal(payload, []byte("[DONE]")) {
			terminal = true
			return
		}
		if !gjson.ValidBytes(payload) {
			return
		}
		item := gjson.ParseBytes(payload)
		if value := item.Get("error"); value.Exists() && value.Type != gjson.Null || item.Get("type").String() == "error" || item.Get("type").String() == "response.failed" || item.Get("status").String() == "failed" || item.Get("response.status").String() == "failed" {
			failed = true
		}
		kind := item.Get("type").String()
		if kind == "response.output_text.delta" && schedulerProbeText(item.Get("delta")) || kind == "content_block_delta" && schedulerProbeText(item.Get("delta.text")) {
			text = true
		}
		if kind == "content_block_start" && item.Get("content_block.type").String() == "text" && schedulerProbeText(item.Get("content_block.text")) {
			text = true
		}
		if kind == "response.completed" || kind == "message_stop" || item.Get("status").String() == "completed" {
			terminal = true
		}
		for _, choice := range item.Get("choices").Array() {
			for _, path := range []string{"delta.content", "message.content", "text"} {
				if schedulerProbeText(choice.Get(path)) {
					text = true
				}
			}
			if finish := choice.Get("finish_reason").String(); finish == "stop" || finish == "length" {
				terminal = true
			}
		}
		for _, output := range item.Get("output").Array() {
			for _, content := range output.Get("content").Array() {
				if content.Get("type").String() == "output_text" && schedulerProbeText(content.Get("text")) {
					text = true
				}
			}
		}
		for _, output := range item.Get("response.output").Array() {
			for _, content := range output.Get("content").Array() {
				if content.Get("type").String() == "output_text" && schedulerProbeText(content.Get("text")) {
					text = true
				}
			}
		}
		for _, candidate := range item.Get("candidates").Array() {
			for _, part := range candidate.Get("content.parts").Array() {
				if !part.Get("thought").Bool() && schedulerProbeText(part.Get("text")) {
					text = true
				}
			}
			if finish := candidate.Get("finishReason").String(); finish == "STOP" || finish == "MAX_TOKENS" {
				terminal = true
			}
		}
		for _, content := range item.Get("content").Array() {
			if content.Get("type").String() == "text" && schedulerProbeText(content.Get("text")) {
				text = true
			}
		}
		if stop := item.Get("stop_reason").String(); stop == "end_turn" || stop == "max_tokens" {
			terminal = true
		}
	}
	trimmed := bytes.TrimSpace(body)
	if gjson.ValidBytes(trimmed) {
		inspect(trimmed)
	} else {
		for line := range bytes.SplitSeq(trimmed, []byte{'\n'}) {
			if payload, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
				inspect(bytes.TrimSpace(payload))
			}
		}
	}
	return text && terminal && !failed
}

func schedulerProbeText(value gjson.Result) bool {
	return value.Type == gjson.String && strings.TrimSpace(value.String()) != ""
}

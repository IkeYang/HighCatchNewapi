package controller

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/tidwall/gjson"
)

var quarantineWorkerOnce sync.Once

func StartUpstreamQuarantineWorker(ctx context.Context) {
	quarantineWorkerOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					runQuarantineProbe(ctx)
				}
			}
		}()
	})
}
func runQuarantineProbe(parent context.Context) {
	store := service.UpstreamQuarantineStore()
	if store == nil {
		return
	}
	if err := service.SyncQuarantineProbePolicy(); err != nil {
		return
	}
	task, err := store.Claim()
	if err != nil || task == nil {
		return
	}
	start := time.Now()
	result := quarantine.Result{Reason: "internal_error"}
	defer func() {
		if recover() != nil {
			result = quarantine.Result{Reason: "internal_error"}
		}
		result.LatencyMS = time.Since(start).Milliseconds()
		if store.Complete(*task, result) != nil {
			common.SysError("quarantine probe result could not be persisted")
		}
	}()
	ctx, cancel := context.WithTimeout(parent, quarantine.HTMLProbeTimeout)
	defer cancel()
	target, err := service.PrepareQuarantineProbe(ctx, task)
	if err != nil {
		result.Reason = "upstream_failure"
		if _, validErr := service.QuarantineProbeTarget(*task); validErr != nil {
			result.Reason = "canceled"
		}
		return
	}
	done := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				if _, err := service.QuarantineProbeTarget(*task); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { close(stop); <-done }()
	endpoint := string(constant.EndpointTypeOpenAIResponse)
	if task.Config.Protocol == "chat_completions" {
		endpoint = string(constant.EndpointTypeOpenAI)
	}
	tested := testChannel(ctx, target, 0, task.Model, endpoint, true, channelTestOptions{probeCategory: "quarantine", recoveryProbe: true, quarantineProbe: true, group: task.Config.Groups[0], configureProbe: func(request dto.Request) error {
		request.SetModelName(task.Model)
		return configureQuarantineStreamingProbeRequest(request)
	}, probeBodyLimit: 2 << 20, beforeDispatch: func() error { _, err := service.QuarantineProbeTarget(*task); return err }})
	if ctx.Err() != nil {
		result.Reason = "timeout"
		if errors.Is(ctx.Err(), context.Canceled) {
			result.Reason = "canceled"
		}
		return
	}
	if errors.Is(tested.localErr, service.ErrProbeDeferred) {
		result.Reason = "deferred_budget"
		return
	}
	if tested.localErr != nil || tested.newAPIError != nil {
		result.Reason = "upstream_failure"
		return
	}
	if _, err := service.QuarantineProbeTarget(*task); err != nil {
		result.Reason = "canceled"
		return
	}
	html, reason := extractQuarantineHTML(tested.responseBody)
	result.HTML = html
	result.Reason = reason
	result.Success = reason == "completed"
	if tested.usage != nil && tested.relayInfo != nil && !tested.relayInfo.PerformanceInputTokensEstimated && !common.GetContextKeyBool(tested.context, constant.ContextKeyLocalCountTokens) {
		result.InputTokens = int64(min(math.MaxInt32, max(0, tested.usage.PromptTokens, tested.usage.InputTokens)))
		result.OutputTokens = int64(min(math.MaxInt32, max(0, tested.usage.CompletionTokens, tested.usage.OutputTokens)))
	}
}
func configureQuarantineStreamingProbeRequest(request dto.Request) error {
	if err := configureQuarantineProbeRequest(request); err != nil {
		return err
	}
	switch req := request.(type) {
	case *dto.GeneralOpenAIRequest:
		req.Stream = common.GetPointer(true)
	case *dto.OpenAIResponsesRequest:
		req.Stream = common.GetPointer(true)
	}
	return nil
}
func configureQuarantineProbeRequest(request dto.Request) error {
	switch req := request.(type) {
	case *dto.GeneralOpenAIRequest:
		req.Messages = []dto.Message{{Role: "user", Content: quarantine.Prompt}}
		req.MaxTokens = nil
		req.MaxCompletionTokens = common.GetPointer(uint(12000))
		req.ReasoningEffort = "low"
		req.Tools = nil
		req.Functions = nil
		req.ToolChoice = nil
		req.Stream = common.GetPointer(false)
	case *dto.OpenAIResponsesRequest:
		input, err := common.Marshal([]map[string]string{{"role": "user", "content": quarantine.Prompt}})
		if err != nil {
			return err
		}
		req.Input = input
		req.MaxOutputTokens = common.GetPointer(uint(12000))
		req.Reasoning = &dto.Reasoning{Effort: "low"}
		req.Tools = nil
		req.PreviousResponseID = ""
		req.Stream = common.GetPointer(false)
	default:
		return errors.New("quarantine probe requires OpenAI-compatible text generation")
	}
	return nil
}
func extractQuarantineHTML(body []byte) (string, string) {
	if !gjson.ValidBytes(body) {
		var completed []byte
		var chatText strings.Builder
		chatStopped, chatDone := false, false
		for line := range bytes.SplitSeq(body, []byte{'\n'}) {
			line = bytes.TrimSpace(line)
			if !bytes.HasPrefix(line, []byte("data:")) {
				continue
			}
			payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
			if bytes.Equal(payload, []byte("[DONE]")) {
				chatDone = true
				continue
			}
			if !gjson.ValidBytes(payload) {
				return "", "incomplete_output"
			}
			event := gjson.ParseBytes(payload)
			switch event.Get("type").String() {
			case "error", "response.failed":
				return "", "upstream_failure"
			case "response.incomplete":
				return "", "incomplete_output"
			case "response.completed":
				completed = []byte(event.Get("response").Raw)
			}
			if e := event.Get("error"); e.Exists() && e.Type != gjson.Null {
				return "", "upstream_failure"
			}
			for _, choice := range event.Get("choices").Array() {
				if choice.Get("index").Int() != 0 {
					continue
				}
				chatText.WriteString(choice.Get("delta.content").String())
				if finish := choice.Get("finish_reason"); finish.Exists() && finish.Type != gjson.Null {
					if finish.String() != "stop" {
						return "", "incomplete_output"
					}
					chatStopped = true
				}
			}
		}
		if len(completed) == 0 && chatStopped && chatDone && chatText.Len() > 0 {
			var err error
			completed, err = common.Marshal(map[string]any{"choices": []any{map[string]any{
				"finish_reason": "stop", "message": map[string]string{"content": chatText.String()},
			}}})
			if err != nil {
				return "", "incomplete_output"
			}
		}
		body = completed
	}
	if !gjson.ValidBytes(body) {
		return "", "incomplete_output"
	}
	response := gjson.ParseBytes(body)
	if e := response.Get("error"); e.Exists() && e.Type != gjson.Null {
		return "", "upstream_failure"
	}
	text := ""
	complete := false
	if choices := response.Get("choices").Array(); len(choices) > 0 {
		complete = choices[0].Get("finish_reason").String() == "stop"
		if content := choices[0].Get("message.content"); content.Type == gjson.String {
			text = content.String()
		}
	}
	if response.Get("status").String() == "completed" {
		complete = true
		for _, item := range response.Get("output").Array() {
			for _, part := range item.Get("content").Array() {
				if part.Get("type").String() == "output_text" {
					text += part.Get("text").String()
				}
			}
		}
	}
	if !complete || text == "" {
		return "", "incomplete_output"
	}
	lower := strings.ToLower(text)
	start := strings.Index(lower, "<!doctype html")
	if start < 0 {
		start = strings.Index(lower, "<html")
	}
	end := strings.LastIndex(lower, "</html>")
	if start < 0 || end < start {
		return "", "invalid_html"
	}
	html := strings.TrimSpace(text[start : end+len("</html>")])
	normalized := bytes.ToLower([]byte(html))
	if !bytes.Contains(normalized, []byte("<svg")) || !bytes.Contains(normalized, []byte("</svg>")) {
		return "", "invalid_html"
	}
	if len(html) > quarantine.MaxHTMLBytes {
		return "", "output_too_large"
	}
	return html, "completed"
}

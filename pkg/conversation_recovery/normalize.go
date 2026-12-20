package conversationrecovery

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
)

func canonicalObject(body []byte) ([]byte, error) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, errors.New("invalid recovery JSON")
	}
	if invalidStructure(gjson.ParseBytes(body), 0) {
		return nil, errors.New("recovery JSON depth exceeded")
	}
	var object map[string]common.RawMessage
	if err := common.Unmarshal(body, &object); err != nil {
		return nil, err
	}
	// Canonicalize nested objects too, without float64 rounding of integers.
	for key, value := range object {
		object[key] = canonicalValue(gjson.ParseBytes(value))
	}
	return common.Marshal(object)
}

func invalidStructure(value gjson.Result, depth int) bool {
	if depth > 128 {
		return true
	}
	deep := false
	keys := map[string]bool{}
	if value.IsObject() || value.IsArray() {
		value.ForEach(func(k, v gjson.Result) bool {
			if value.IsObject() {
				if keys[k.String()] {
					deep = true
					return false
				}
				keys[k.String()] = true
			}
			deep = invalidStructure(v, depth+1)
			return !deep
		})
	}
	return deep
}

func canonicalValue(value gjson.Result) []byte {
	if value.IsObject() {
		m := map[string]common.RawMessage{}
		value.ForEach(func(k, v gjson.Result) bool { m[k.String()] = canonicalValue(v); return true })
		b, _ := common.Marshal(m)
		return b
	}
	if value.IsArray() {
		a := []common.RawMessage{}
		for _, v := range value.Array() {
			a = append(a, canonicalValue(v))
		}
		b, _ := common.Marshal(a)
		return b
	}
	return []byte(value.Raw)
}

func (s *Store) portableInput(a *Attempt, body []byte) ([]byte, []common.RawMessage, int, string) {
	scope := a.scope
	root := gjson.ParseBytes(body)
	if root.Get("background").Bool() {
		return nil, nil, 0, "background_not_recoverable"
	}
	if hasResource(root, false, 0) {
		return nil, nil, 0, "provider_resource_not_recoverable"
	}
	for _, tool := range root.Get("tools").Array() {
		if kind := tool.Get("type").String(); kind != "function" && kind != "custom" {
			return nil, nil, 0, "hosted_tool_not_recoverable"
		}
	}
	params := map[string]common.RawMessage{}
	if err := common.Unmarshal(body, &params); err != nil {
		return nil, nil, 0, "invalid_recovery_request"
	}
	delete(params, "input")
	delete(params, "previous_response_id")
	paramBytes, _ := common.Marshal(params)
	var history, skip []common.RawMessage
	preferred := 0
	var latest []common.RawMessage
	if previous := root.Get("previous_response_id"); previous.Exists() && previous.Type != gjson.Null && previous.String() != "" {
		cp, ok := s.state.Checkpoints[hash(scope, "response:"+previous.String())]
		if !ok {
			return nil, nil, 0, "unknown_previous_response"
		}
		if reason := s.verifyProducer(a, cp); reason != "" {
			return nil, nil, 0, reason
		}
		if cp.Conflicted {
			return nil, nil, 0, "conflicting_private_history"
		}
		var err error
		history, err = s.items(cp.Head)
		if err != nil {
			return nil, nil, 0, "recovery_checkpoint_missing"
		}
		history = slices.Clone(history)
		latest = history
		if cp.Migrated {
			preferred = cp.Producer
		}
		cp.Updated = s.cfg.Now().UnixNano()
		cp.Expires = s.cfg.Now().Add(s.cfg.TTL).UnixNano()
		s.state.Checkpoints[hash(scope, "response:"+previous.String())] = cp
	}
	input := root.Get("input")
	var rawItems []gjson.Result
	if input.Type == gjson.String {
		raw, _ := common.Marshal(map[string]any{"role": "user", "content": input.String()})
		rawItems = []gjson.Result{gjson.ParseBytes(raw)}
	} else if input.IsArray() {
		rawItems = input.Array()
	} else {
		return nil, nil, 0, "missing_recovery_input"
	}
	for _, item := range rawItems {
		kind := item.Get("type").String()
		// A single item reference is not the same as previous_response_id:
		// importing its entire producer history could add unwanted context.
		if kind == "item_reference" {
			return nil, nil, 0, "item_reference_not_recoverable"
		}
		if kind == "reasoning" || kind == "compaction" || kind == "item_reference" || item.Get("encrypted_content").Exists() {
			markers := opaqueMarkers(item)
			if kind == "item_reference" {
				markers = []string{"item:" + item.Get("id").String()}
			}
			if len(markers) == 0 {
				return nil, nil, 0, "unknown_private_history"
			}
			var cp checkpoint
			var known bool
			for _, marker := range markers {
				found, ok := s.state.Checkpoints[hash(scope, marker)]
				if !ok {
					return nil, nil, 0, "unknown_private_history"
				}
				if reason := s.verifyProducer(a, found); reason != "" {
					return nil, nil, 0, reason
				}
				if found.Conflicted {
					return nil, nil, 0, "conflicting_private_history"
				}
				if known && found.Head != cp.Head {
					return nil, nil, 0, "conflicting_private_history"
				}
				cp, known = found, true
			}
			base, err := s.items(cp.Head)
			if err != nil {
				return nil, nil, 0, "recovery_checkpoint_missing"
			}
			if len(latest) > 0 && !prefixItems(latest, base) && !prefixItems(base, latest) {
				return nil, nil, 0, "conflicting_private_history"
			}
			if len(base) >= len(latest) {
				latest = base
				if cp.Migrated {
					preferred = cp.Producer
				}
			}
			if prefixItems(history, base) {
				skip = base[len(history):]
				history = slices.Clone(base)
			} else if !prefixItems(base, history) {
				return nil, nil, 0, "conflicting_private_history"
			}
			for _, marker := range markers {
				cp.Updated = s.cfg.Now().UnixNano()
				cp.Expires = s.cfg.Now().Add(s.cfg.TTL).UnixNano()
				s.state.Checkpoints[hash(scope, marker)] = cp
			}
			continue
		}
		normalized, diagnostic := portableItemDetailed(item)
		if diagnostic != "" {
			a.Diagnostic = diagnostic
			return nil, nil, 0, "unsupported_recovery_item"
		}
		if len(skip) > 0 {
			if bytes.Equal(skip[0], normalized) {
				skip = skip[1:]
				continue
			}
			// A new user question or a supplied tool result may omit repeated
			// visible output. Modified assistant history is not guessed away.
			if gjson.GetBytes(normalized, "role").String() == "assistant" {
				return nil, nil, 0, "conflicting_private_history"
			}
			skip = nil
		}
		history = append(history, normalized)
	}
	if len(history) == 0 {
		return nil, nil, 0, "missing_recovery_input"
	}
	if !completeToolHistory(history) {
		return nil, nil, 0, "incomplete_tool_history"
	}
	return paramBytes, history, preferred, ""
}

// Legacy checkpoints still support the original owner path, but cannot prove
// credential continuity for proactive migration. A changed recorded identity
// fails closed even when the visible history happens to match.
func (s *Store) verifyProducer(a *Attempt, cp checkpoint) string {
	a.PrivateHistory = true
	if cp.Scope != a.scope {
		return "conflicting_private_history"
	}
	if cp.Identity == "" || s.cfg.ProducerIdentity == nil {
		a.ownersVerified = false
		return ""
	}
	identity, found := s.cfg.ProducerIdentity(cp.Producer)
	if !found || identity == "" || identity != cp.Identity {
		return "recovery_producer_identity_changed"
	}
	a.verifiedOwners[cp.Producer] = cp.Identity
	return ""
}

func prefixItems(prefix, items []common.RawMessage) bool {
	if len(prefix) > len(items) {
		return false
	}
	for i := range prefix {
		if !bytes.Equal(prefix[i], items[i]) {
			return false
		}
	}
	return true
}

func rebuild(params []byte, items []common.RawMessage) ([]byte, error) {
	var object map[string]common.RawMessage
	if err := common.Unmarshal(params, &object); err != nil {
		return nil, err
	}
	input, err := common.Marshal(items)
	if err != nil {
		return nil, err
	}
	object["input"] = input
	delete(object, "previous_response_id")
	return common.Marshal(object)
}

// Resource references embedded in schema/metadata are ordinary user data.
// Actual provider resources cannot be reconstructed by this text checkpoint.
func hasResource(value gjson.Result, allowPrevious bool, depth int) bool {
	if depth > 128 {
		return true
	}
	blocked := false
	value.ForEach(func(k, v gjson.Result) bool {
		key := k.String()
		if key == "metadata" || key == "parameters" || key == "schema" {
			return true
		}
		if key == "previous_response_id" {
			return true
		}
		if key == "conversation" || key == "file_id" || key == "vector_store_ids" || key == "container_id" || key == "container" {
			if v.Type != gjson.Null && v.String() != "" && !(v.IsArray() && len(v.Array()) == 0) {
				blocked = true
				return false
			}
		}
		if key == "type" && (v.String() == "container_reference" || v.String() == "computer_call_output") {
			blocked = true
			return false
		}
		if v.IsObject() || v.IsArray() {
			blocked = hasResource(v, allowPrevious, depth+1)
		}
		return !blocked
	})
	return blocked
}

func portableItem(item gjson.Result) (common.RawMessage, bool) {
	b, reason := portableItemDetailed(item)
	return b, reason == ""
}

// URL citations describe visible text without a provider-owned resource. Keep
// their exact data; resource citations and unknown extensions stay unsupported.
func portableTextAnnotations(value gjson.Result) bool {
	if !value.Exists() {
		return true
	}
	if !value.IsArray() || len(value.Array()) > 128 {
		return false
	}
	for _, annotation := range value.Array() {
		if !annotation.IsObject() || annotation.Get("type").String() != "url_citation" {
			return false
		}
		fields := 0
		valid := true
		annotation.ForEach(func(k, v gjson.Result) bool {
			fields++
			switch k.String() {
			case "type", "url", "title", "start_index", "end_index":
			default:
				valid = false
			}
			return valid
		})
		if !valid || fields != 5 || annotation.Get("title").Type != gjson.String || annotation.Get("url").Type != gjson.String {
			return false
		}
		link, err := url.Parse(annotation.Get("url").String())
		if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.Host == "" {
			return false
		}
		start, end := annotation.Get("start_index"), annotation.Get("end_index")
		if start.Type != gjson.Number || end.Type != gjson.Number || start.Float() != float64(start.Int()) || end.Float() != float64(end.Int()) || start.Int() < 0 || end.Int() > 1<<31-1 || end.Int() < start.Int() {
			return false
		}
	}
	return true
}

func portableItemDetailed(item gjson.Result) (common.RawMessage, string) {
	if !item.IsObject() || hasResource(item, false, 0) {
		return nil, "item_shape"
	}
	kind := item.Get("type").String()
	var object map[string]common.RawMessage
	if common.Unmarshal([]byte(item.Raw), &object) != nil {
		return nil, "item_json"
	}
	delete(object, "id")
	delete(object, "status")
	switch kind {
	case "additional_tools":
		if role := item.Get("role").String(); role != "" && role != "developer" {
			return nil, "tool_declaration_role"
		}
		// A declaration is request data, not proof that a hosted action ran.
		// Keep unfamiliar capabilities/extensions; retry safety is evaluated
		// independently against actual execution and delivery evidence.
		if !item.Get("tools").IsArray() {
			return nil, "tool_declaration_shape"
		}
		for _, tool := range item.Get("tools").Array() {
			if !tool.IsObject() {
				return nil, "tool_declaration_shape"
			}
		}
	case "", "message":
		role := item.Get("role").String()
		if !slices.Contains([]string{"user", "assistant", "system", "developer"}, role) {
			return nil, "message_role"
		}
		object["type"] = common.RawMessage(`"message"`)
		content := item.Get("content")
		var parts []common.RawMessage
		if content.Type == gjson.String {
			typ := "input_text"
			if role == "assistant" {
				typ = "output_text"
			}
			b, _ := common.Marshal(map[string]any{"type": typ, "text": content.String()})
			parts = append(parts, b)
		} else if content.IsArray() {
			for _, part := range content.Array() {
				switch part.Get("type").String() {
				case "text", "input_text", "output_text":
					if part.Get("text").Type != gjson.String {
						return nil, "text_shape"
					}
					annotations := part.Get("annotations")
					if !portableTextAnnotations(annotations) {
						return nil, "text_annotations"
					}
					typ := "input_text"
					if role == "assistant" {
						typ = "output_text"
					}
					textPart := map[string]any{"type": typ, "text": part.Get("text").String()}
					if len(annotations.Array()) > 0 {
						textPart["annotations"] = common.RawMessage(canonicalValue(annotations))
					}
					b, _ := common.Marshal(textPart)
					parts = append(parts, b)
				case "input_image":
					if role != "user" || part.Get("image_url").Type != gjson.String {
						return nil, "image_shape"
					}
					parts = append(parts, canonicalValue(part))
				case "input_file":
					if role != "user" || (!part.Get("file_data").Exists() && !part.Get("file_url").Exists()) {
						return nil, "file_shape"
					}
					parts = append(parts, canonicalValue(part))
				case "refusal":
					if role != "assistant" || part.Get("refusal").Type != gjson.String {
						return nil, "refusal_shape"
					}
					parts = append(parts, canonicalValue(part))
				default:
					return nil, "content_type"
				}
			}
		} else {
			return nil, "content_shape"
		}
		b, _ := common.Marshal(parts)
		object["content"] = b
	case "function_call", "custom_tool_call":
		if item.Get("call_id").String() == "" || item.Get("name").String() == "" {
			return nil, "tool_call_fields"
		}
		if kind == "function_call" && item.Get("arguments").Type != gjson.String {
			return nil, "function_arguments"
		}
		if kind == "custom_tool_call" && item.Get("input").Type != gjson.String {
			return nil, "custom_tool_input"
		}
	case "function_call_output", "custom_tool_call_output":
		if item.Get("call_id").String() == "" || !item.Get("output").Exists() {
			return nil, "tool_output_fields"
		}
	default:
		return nil, "item_type"
	}
	b, err := common.Marshal(object)
	if err != nil {
		return nil, "item_json"
	}
	return b, ""
}

func completeToolHistory(items []common.RawMessage) bool {
	pending := map[string]string{}
	seen := map[string]bool{}
	for _, b := range items {
		i := gjson.ParseBytes(b)
		kind, id := i.Get("type").String(), i.Get("call_id").String()
		if kind == "function_call" || kind == "custom_tool_call" {
			if seen[id] {
				return false
			}
			seen[id] = true
			pending[id] = kind
		}
		if kind == "function_call_output" || kind == "custom_tool_call_output" {
			expected := strings.TrimSuffix(kind, "_output")
			if pending[id] != expected {
				return false
			}
			delete(pending, id)
		}
	}
	return len(pending) == 0
}

func opaqueMarkers(item gjson.Result) []string {
	var markers []string
	if encrypted := item.Get("encrypted_content"); encrypted.Type == gjson.String && encrypted.String() != "" {
		markers = append(markers, "encrypted:"+encrypted.String())
	}
	if id := item.Get("id"); id.Type == gjson.String && id.String() != "" {
		markers = append(markers, "item:"+id.String())
	}
	return markers
}

// IsAdvisoryMetadataEvent recognizes descriptive provider metadata, not an
// output item or action. Unknown envelope fields remain unsafe so a provider
// cannot hide an actionable event behind the metadata event name.
func IsAdvisoryMetadataEvent(root gjson.Result) bool {
	if !root.IsObject() || root.Get("type").Type != gjson.String || root.Get("type").String() == "" || invalidStructure(root, 0) {
		return false
	}
	eventType := root.Get("type").String()
	if eventType == "codex.response.metadata" {
		// Native Codex sends transport headers before response.created, even
		// when the following response only rejects invalid encrypted input.
		valid := root.Get("headers").IsObject()
		root.ForEach(func(key, value gjson.Result) bool {
			if key.String() != "type" && key.String() != "headers" {
				valid = false
			}
			return valid
		})
		root.Get("headers").ForEach(func(key, value gjson.Result) bool {
			valid = valid && value.Type == gjson.String
			return valid
		})
		return valid
	}
	if eventType == "codex.rate_limits" {
		valid := root.Get("rate_limits").IsObject() || root.Get("rate_limits").Type == gjson.Null
		root.ForEach(func(key, value gjson.Result) bool {
			switch key.String() {
			case "type":
			case "plan_type":
				valid = valid && (value.Type == gjson.String || value.Type == gjson.Null)
			case "rate_limits", "code_review_rate_limits", "credits", "promo":
				valid = valid && (value.IsObject() || value.Type == gjson.Null)
			case "additional_rate_limits":
				valid = valid && (value.IsArray() || value.IsObject() || value.Type == gjson.Null)
			default:
				valid = false
			}
			return valid
		})
		return valid
	}
	if !root.Get("metadata").IsObject() {
		return false
	}
	if eventType != "response.metadata" {
		lowerType := strings.ToLower(eventType)
		if strings.Contains(lowerType, "action") || strings.Contains(lowerType, "tool") || strings.Contains(lowerType, "call") || strings.Contains(lowerType, "output") || strings.Contains(lowerType, "error") {
			return false
		}
		sequence, responseID := root.Get("sequence_number"), root.Get("response_id")
		if sequence.Type != gjson.Number || sequence.Float() < 0 || sequence.Float() != float64(sequence.Int()) ||
			responseID.Type != gjson.String || responseID.String() == "" {
			return false
		}
	}
	seen := make(map[string]bool, 4)
	valid := true
	root.ForEach(func(key, value gjson.Result) bool {
		name := key.String()
		if seen[name] {
			valid = false
			return false
		}
		seen[name] = true
		switch name {
		case "type":
			valid = value.Type == gjson.String && value.String() == eventType
		case "sequence_number":
			valid = value.Type == gjson.Number && value.Float() >= 0 && value.Float() == float64(value.Int())
		case "response_id":
			valid = value.Type == gjson.String
		case "metadata":
			valid = value.IsObject()
		default:
			valid = false
		}
		return valid
	})
	return valid
}

// IsAdvisoryQueuedEvent recognizes an accepted queued-state notification only
// when its response cannot contain already generated output or actions.
func IsAdvisoryQueuedEvent(root gjson.Result) bool {
	if !root.IsObject() || root.Get("type").String() != "response.queued" || invalidStructure(root, 0) {
		return false
	}
	sequence := root.Get("sequence_number")
	response := root.Get("response")
	if sequence.Type != gjson.Number || sequence.Float() < 0 || sequence.Float() != float64(sequence.Int()) ||
		!response.IsObject() || response.Get("id").Type != gjson.String || response.Get("id").String() == "" ||
		response.Get("status").Type != gjson.String || response.Get("status").String() != "queued" {
		return false
	}
	if output := response.Get("output"); output.Exists() && (!output.IsArray() || len(output.Array()) != 0) {
		return false
	}
	valid := true
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.String() {
		case "type":
			valid = value.Type == gjson.String && value.String() == "response.queued"
		case "sequence_number":
			valid = value.Type == gjson.Number && value.Float() >= 0 && value.Float() == float64(value.Int())
		case "response":
			valid = value.IsObject() && value.Get("id").Type == gjson.String && value.Get("id").String() != "" &&
				value.Get("status").Type == gjson.String && value.Get("status").String() == "queued" &&
				(!value.Get("output").Exists() || value.Get("output").IsArray() && len(value.Get("output").Array()) == 0)
		default:
			valid = false
		}
		return valid
	})
	return valid
}

func (s *Store) Observe(a *Attempt, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(a) || !a.started || a.invalid {
		return
	}
	defer func() {
		// The retained corpus changes only at request/attempt boundaries. Do
		// not scan every stored blob for every individual streamed token.
		if a.invalid || s.retainedBytes+s.activeSize() > s.cfg.MaxBytes {
			a.invalid = true
			a.unsafe = true
			a.output = nil
			a.markers = nil
			a.deltas = nil
			a.doneItems = nil
			a.observedBytes = 0
		}
	}()
	if len(data) > s.cfg.MaxTurnBytes {
		a.invalid = true
		a.unsafe = true
		return
	}
	root := gjson.ParseBytes(data)
	if !gjson.ValidBytes(data) || !root.IsObject() {
		a.invalid = true
		a.unsafe = true
		return
	}
	if IsAdvisoryQueuedEvent(root) {
		return
	}
	if IsAdvisoryMetadataEvent(root) {
		return
	}
	kind := root.Get("type").String()
	if kind == "response.refusal.delta" || kind == "response.refusal.done" {
		a.invalid = true
		return
	}
	if kind == "response.output_text.delta" {
		delta := root.Get("delta").String()
		a.observedBytes += len(delta)
		if a.observedBytes > s.cfg.MaxTurnBytes {
			a.invalid = true
			return
		}
		key := strconv.Itoa(int(root.Get("output_index").Int())) + ":" + strconv.Itoa(int(root.Get("content_index").Int()))
		if len(a.deltas) >= 1024 && a.deltas[key] == nil {
			a.invalid = true
			return
		}
		if a.deltas[key] == nil {
			a.deltas[key] = sha256.New()
		}
		_, _ = a.deltas[key].Write([]byte(delta))
	}
	if item := root.Get("item"); item.Exists() {
		itemType := item.Get("type").String()
		if itemType != "message" && itemType != "reasoning" && itemType != "compaction" {
			a.unsafe = true
		}
		if kind == "response.output_item.done" && itemType != "reasoning" && itemType != "compaction" {
			b, ok := portableItem(item)
			if !ok {
				a.invalid = true
				return
			}
			a.observedBytes += len(b)
			if a.observedBytes > s.cfg.MaxTurnBytes || len(a.doneItems) >= 1024 {
				a.invalid = true
				return
			}
			a.doneItems[int(root.Get("output_index").Int())] = b
		}
	}
	if strings.HasPrefix(kind, "response.function_call_arguments.") || strings.HasPrefix(kind, "response.custom_tool_call_input.") {
		a.unsafe = true
	}
	safeEvent := kind == "" || slices.Contains([]string{"response.created", "response.in_progress", "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled", "error", "response.error"}, kind)
	if slices.Contains([]string{"response.output_text.delta", "response.output_text.done", "response.reasoning_text.delta", "response.reasoning_text.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_summary_part.added", "response.reasoning_summary_part.done", "response.content_part.added", "response.content_part.done", "response.output_item.added", "response.output_item.done", "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.custom_tool_call_input.delta", "response.custom_tool_call_input.done"}, kind) {
		safeEvent = true
	}
	if !safeEvent {
		a.unsafe = true
		a.invalid = true
		return
	}
	response := root.Get("response")
	if !response.IsObject() {
		response = root
	}
	for _, item := range response.Get("output").Array() {
		if k := item.Get("type").String(); k != "message" && k != "reasoning" && k != "compaction" {
			a.unsafe = true
		}
	}
	if kind != "response.completed" && kind != "response.done" && kind != "" {
		return
	}
	if response.Get("status").String() != "completed" || !response.Get("output").IsArray() {
		return
	}
	terminalItems := response.Get("output").Array()
	for index, item := range a.doneItems {
		if index < 0 || index >= len(terminalItems) {
			a.invalid = true
			return
		}
		b, ok := portableItem(terminalItems[index])
		if !ok || !bytes.Equal(item, b) {
			a.invalid = true
			return
		}
	}
	for key, text := range a.deltas {
		idx, part, _ := strings.Cut(key, ":")
		i, _ := strconv.Atoi(idx)
		j, _ := strconv.Atoi(part)
		if i < 0 || i >= len(terminalItems) {
			a.invalid = true
			return
		}
		parts := terminalItems[i].Get("content").Array()
		if j < 0 || j >= len(parts) {
			a.invalid = true
			return
		}
		digest := sha256.Sum256([]byte(parts[j].Get("text").String()))
		if !bytes.Equal(text.Sum(nil), digest[:]) {
			a.invalid = true
			return
		}
	}
	var output []common.RawMessage
	markers := []string{}
	if id := response.Get("id").String(); id != "" {
		markers = append(markers, "response:"+id)
	}
	for _, item := range response.Get("output").Array() {
		if len(markers) > 1024 {
			a.invalid = true
			return
		}
		if kind := item.Get("type").String(); kind == "reasoning" || kind == "compaction" {
			markers = append(markers, opaqueMarkers(item)...)
			continue
		}
		b, ok := portableItem(item)
		if !ok {
			a.invalid = true
			a.unsafe = true
			return
		}
		output = append(output, b)
		if id := item.Get("id").String(); id != "" {
			markers = append(markers, "item:"+id)
		}
	}
	if itemsSize(output) > s.cfg.MaxTurnBytes {
		a.invalid = true
		return
	}
	input, err := s.items(s.state.Turns[a.key].Head)
	if err != nil || itemsSize(input)+itemsSize(output)+len(s.blobs[s.state.Turns[a.key].Params]) > s.cfg.MaxTurnBytes {
		a.invalid = true
		return
	}
	a.terminal = true
	a.output = output
	a.markers = markers
}

// LossyPrivateInput derives a bounded request that can continue without opaque
// provider history. It never edits the source bytes or replays tool actions.
func LossyPrivateInput(body []byte, maxBytes int) ([]byte, int, string) {
	if len(body) == 0 || len(body) > maxBytes {
		return nil, 0, "size_limit"
	}
	canonical, err := canonicalObject(body)
	if err != nil {
		return nil, 0, "invalid_json"
	}
	root := gjson.ParseBytes(canonical)
	if root.Get("background").Bool() || hasResource(root, false, 0) {
		return nil, 0, "provider_state"
	}
	for _, tool := range root.Get("tools").Array() {
		if kind := tool.Get("type").String(); kind != "function" && kind != "custom" {
			return nil, 0, "hosted_tool"
		}
	}
	var object map[string]common.RawMessage
	if common.Unmarshal(canonical, &object) != nil {
		return nil, 0, "invalid_json"
	}
	removed := 0
	if previous := root.Get("previous_response_id"); previous.Exists() && previous.Type != gjson.Null && previous.String() != "" {
		delete(object, "previous_response_id")
		removed++
	}
	input := root.Get("input")
	if input.Type == gjson.String {
		if strings.TrimSpace(input.String()) == "" || removed == 0 {
			return nil, 0, "empty_context"
		}
	} else if input.IsArray() {
		items := []common.RawMessage{}
		visible := false
		for _, item := range input.Array() {
			if !item.IsObject() {
				return nil, 0, "item_shape"
			}
			kind := item.Get("type").String()
			if kind != "reasoning" && kind != "compaction" && kind != "compaction_summary" && item.Get("encrypted_content").Exists() {
				return nil, 0, "unknown_private_item"
			}
			switch kind {
			case "compaction", "compaction_summary":
				if encrypted := item.Get("encrypted_content"); !encrypted.Exists() || encrypted.Type != gjson.String {
					return nil, 0, "unknown_compaction"
				}
				removed++
				continue
			case "reasoning":
				if encrypted := item.Get("encrypted_content"); encrypted.Exists() {
					if encrypted.Type != gjson.String {
						return nil, 0, "reasoning_shape"
					}
					removed++
					continue
				}
				valid := true
				item.ForEach(func(k, v gjson.Result) bool {
					switch k.String() {
					case "type", "id", "summary", "content", "encrypted_content", "status":
					default:
						valid = false
					}
					return valid
				})
				if !valid {
					return nil, 0, "reasoning_extension"
				}
				// Public reasoning text can survive as ordinary historical text.
				// A provider reasoning item/id is never sent to the replacement.
				var publicText []common.RawMessage
				for _, field := range []string{"summary", "content"} {
					value := item.Get(field)
					if !value.Exists() || value.Type == gjson.Null {
						continue
					}
					if !value.IsArray() {
						return nil, 0, "reasoning_shape"
					}
					for _, part := range value.Array() {
						if part.Get("text").Type != gjson.String || (part.Get("type").String() != "summary_text" && part.Get("type").String() != "reasoning_text") {
							return nil, 0, "reasoning_shape"
						}
						if strings.TrimSpace(part.Get("text").String()) != "" {
							visible = true
							encoded, _ := common.Marshal(map[string]string{"type": "output_text", "text": part.Get("text").String()})
							publicText = append(publicText, encoded)
						}
					}
				}
				if len(publicText) > 0 {
					encoded, e := common.Marshal(map[string]any{"type": "message", "role": "assistant", "content": publicText})
					if e != nil {
						return nil, 0, "item_shape"
					}
					items = append(items, encoded)
				}
				removed++
			case "", "message":
				normalized, reason := portableItemDetailed(item)
				if reason != "" {
					return nil, 0, reason
				}
				normalizedItem := gjson.ParseBytes(normalized)
				for _, part := range normalizedItem.Get("content").Array() {
					if text := part.Get("text"); text.Type == gjson.String && strings.TrimSpace(text.String()) != "" {
						visible = true
					}
				}
				items = append(items, normalized)
			case "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output":
				if item.Get("call_id").Type != gjson.String || strings.TrimSpace(item.Get("call_id").String()) == "" {
					return nil, 0, "tool_call_fields"
				}
				if kind == "function_call" || kind == "custom_tool_call" {
					if item.Get("name").Type != gjson.String || strings.TrimSpace(item.Get("name").String()) == "" {
						return nil, 0, "tool_call_fields"
					}
				} else {
					output := item.Get("output")
					if output.Type != gjson.String {
						return nil, 0, "tool_output_shape"
					}
					if strings.TrimSpace(output.String()) != "" {
						visible = true
					}
				}
				normalized, reason := portableItemDetailed(item)
				if reason != "" {
					return nil, 0, reason
				}
				items = append(items, normalized)
			default:
				// Resources and unknown actions cannot be converted into history.
				return nil, 0, "tool_or_unknown_action"
			}
		}
		if !completeToolHistory(items) {
			return nil, 0, "incomplete_tool_history"
		}
		if len(items) == 0 || !visible {
			return nil, 0, "empty_context"
		}
		object["input"], err = common.Marshal(items)
		if err != nil {
			return nil, 0, "invalid_json"
		}
	} else {
		return nil, 0, "empty_context"
	}
	if removed == 0 {
		return nil, 0, "no_private_state"
	}
	result, err := common.Marshal(object)
	if err != nil || len(result) > maxBytes {
		return nil, 0, "size_limit"
	}
	return result, removed, ""
}

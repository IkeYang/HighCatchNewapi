package conversationrecovery

import (
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
)

// ReadOnlyTools may be repeated before delivery. Declaring a client function
// does not execute it; hosted write tools require separate execution evidence.
func ReadOnlyTools(root gjson.Result) bool {
	if !replayableToolDeclarations(root.Get("tools"), 0) {
		return false
	}
	for _, item := range root.Get("input").Array() {
		if item.Get("type").String() == "additional_tools" && !replayableToolDeclarations(item.Get("tools"), 0) {
			return false
		}
	}
	return !root.Get("background").Bool()
}

// Native Codex can place tool declarations inside input and group client
// functions in namespaces. Neither declaration executes an external action.
func replayableToolDeclarations(tools gjson.Result, depth int) bool {
	if depth > 8 || (tools.Exists() && !tools.IsArray()) {
		return false
	}
	for _, tool := range tools.Array() {
		if !tool.IsObject() {
			return false
		}
		switch tool.Get("type").String() {
		case "", "function", "custom", "web_search", "web_search_preview", "web_search_preview_2025_03_11", "web_fetch":
		case "namespace":
			if tool.Get("name").Type != gjson.String || !tool.Get("tools").IsArray() || !replayableToolDeclarations(tool.Get("tools"), depth+1) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// MigrationInput rebuilds a portable request for a different producer. Private
// state is disposable; unsupported history becomes ordinary contextual text.
// Only complete client-tool pairs remain protocol calls, never pending actions.
func MigrationInput(body []byte, maxBytes int) ([]byte, int, int, string) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() || invalidStructure(gjson.ParseBytes(body), 0) {
		return nil, 0, 0, "invalid_json"
	}
	clean, removed := discardMigrationPrivateState(gjson.ParseBytes(body), 0)
	root := gjson.ParseBytes(clean)
	var object map[string]common.RawMessage
	if common.Unmarshal(clean, &object) != nil {
		return nil, removed, 1, "invalid_json"
	}
	level := 1
	if tools := root.Get("tools"); tools.Exists() {
		portable, dropped := migrationToolDeclarations(tools)
		object["tools"], _ = common.Marshal(portable)
		removed += dropped
		if dropped > 0 && root.Get("tool_choice").String() != "none" {
			level = 2
			object["tool_choice"] = common.RawMessage(`"auto"`)
		}
	}
	input := root.Get("input")
	if input.Type == gjson.String {
		if strings.TrimSpace(input.String()) == "" {
			return nil, removed, level, "current_input_unavailable"
		}
		result, err := common.Marshal(object)
		if err != nil || len(result) > maxBytes {
			return nil, removed, level, "current_input_too_large"
		}
		return result, removed, level, ""
	}
	if !input.IsArray() {
		return nil, removed, level, "current_input_unavailable"
	}
	items := input.Array()
	lastUser := -1
	for i, item := range items {
		if item.Get("role").String() == "user" {
			lastUser = i
		}
	}
	var history []common.RawMessage
	var essential []bool
	visible := false
	for i, item := range items {
		kind, role := item.Get("type").String(), item.Get("role").String()
		keep := role == "system" || role == "developer" || lastUser >= 0 && i >= lastUser
		var normalized common.RawMessage
		switch kind {
		case "reasoning", "compaction", "compaction_summary", "item_reference":
			removed++
			continue
		case "additional_tools":
			tools, dropped := migrationToolDeclarations(item.Get("tools"))
			removed += dropped
			if dropped > 0 && root.Get("tool_choice").String() != "none" {
				level = 2
				object["tool_choice"] = common.RawMessage(`"auto"`)
			}
			if len(tools) == 0 {
				removed++
				continue
			}
			normalized, _ = common.Marshal(map[string]any{"type": "additional_tools", "role": "developer", "tools": tools})
			keep = true
		case "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output":
			// Rebuild protocol fields instead of forwarding provider extensions.
			fields := map[string]common.RawMessage{}
			for _, key := range []string{"type", "call_id", "name", "arguments", "input", "output"} {
				if value := item.Get(key); value.Exists() {
					fields[key] = common.RawMessage(value.Raw)
				}
			}
			if output := item.Get("output"); output.Exists() && output.Type != gjson.String {
				level = 2
				if output.IsArray() {
					wrapper, _ := common.Marshal(map[string]any{"role": "user", "content": common.RawMessage(output.Raw)})
					message, _ := portableItemDetailed(gjson.ParseBytes(wrapper))
					if len(message) > 0 {
						fields["output"] = common.RawMessage(gjson.GetBytes(message, "content").Raw)
					} else {
						fields["output"], _ = common.Marshal(output.Raw)
					}
				} else {
					fields["output"], _ = common.Marshal(output.Raw)
				}
			}
			raw, _ := common.Marshal(fields)
			normalized, _ = portableItemDetailed(gjson.ParseBytes(raw))
			if kind == "function_call" && !gjson.Valid(item.Get("arguments").String()) {
				normalized = nil
			}
		default:
			normalized = migrationVisibleMessage(item)
			if kind != "" && kind != "message" {
				level = 2
			}
		}
		if len(normalized) == 0 {
			normalized = migrationHistoryRecord(item)
			removed++
			level = 2
		}
		if len(normalized) == 0 {
			continue
		}
		history = append(history, normalized)
		essential = append(essential, keep)
		if gjson.GetBytes(normalized, "type").String() == "message" || strings.HasSuffix(kind, "_call_output") {
			visible = true
		}
	}
	if !completeToolHistory(history) {
		// Orphan outputs and pending/duplicate calls are evidence, not work to
		// execute. Retain their visible data without inventing a success result.
		for i, raw := range history {
			item := gjson.ParseBytes(raw)
			if slices.Contains([]string{"function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output"}, item.Get("type").String()) {
				history[i] = migrationHistoryRecord(item)
				visible = true
				removed++
			}
		}
		level = 2
	}
	if len(history) == 0 || !visible {
		return nil, removed, level, "current_input_unavailable"
	}
	object["input"], _ = common.Marshal(history)
	result, err := common.Marshal(object)
	if err != nil {
		return nil, removed, level, "invalid_json"
	}
	if len(result) > maxBytes {
		var current []common.RawMessage
		for i, raw := range history {
			if essential[i] {
				current = append(current, raw)
			}
		}
		// Cropping can split a pair whose call precedes the latest user turn.
		if !completeToolHistory(current) {
			for i, raw := range current {
				if gjson.GetBytes(raw, "call_id").Exists() {
					current[i] = migrationHistoryRecord(gjson.ParseBytes(raw))
				}
			}
		}
		if len(current) == 0 {
			return nil, removed, level, "current_input_too_large"
		}
		object["input"], _ = common.Marshal(current)
		result, err = common.Marshal(object)
		removed += len(history) - len(current)
		level = 3
		if err != nil || len(result) > maxBytes {
			return nil, removed, level, "current_input_too_large"
		}
	}
	return result, removed, level, ""
}

// Protocol-private fields are discarded at any nesting level. Tool schemas
// describe user data and must retain properties named signature or file_id.
func discardMigrationPrivateState(value gjson.Result, depth int) (common.RawMessage, int) {
	if depth > 128 {
		return common.RawMessage(`null`), 1
	}
	removed := 0
	if value.IsObject() {
		kind := strings.ToLower(value.Get("type").String())
		if strings.Contains(kind, "encrypted") || strings.Contains(kind, "ciphertext") || kind == "redacted_thinking" {
			return common.RawMessage(`{}`), 1
		}
		object := map[string]common.RawMessage{}
		value.ForEach(func(key, child gjson.Result) bool {
			name := strings.ToLower(key.String())
			if strings.Contains(name, "encrypted") || strings.Contains(name, "ciphertext") || slices.Contains([]string{"signature", "thinking_signature", "previous_response_id", "conversation", "opaque_state", "provider_state", "turn_state", "file_id", "file_ids", "container_id", "vector_store_id", "vector_store_ids"}, name) || name == "container" && child.String() != "auto" && child.Get("type").String() != "auto" {
				removed++
				return true
			}
			if slices.Contains([]string{"parameters", "schema", "input_schema", "output_schema"}, name) && (child.Get("properties").IsObject() || child.Get("type").Exists() || child.Get("$ref").Exists()) {
				object[key.String()] = common.RawMessage(child.Raw)
				return true
			}
			clean, count := discardMigrationPrivateState(child, depth+1)
			removed += count
			object[key.String()] = clean
			return true
		})
		raw, _ := common.Marshal(object)
		return raw, removed
	}
	if value.IsArray() {
		items := make([]common.RawMessage, 0, len(value.Array()))
		for _, child := range value.Array() {
			clean, count := discardMigrationPrivateState(child, depth+1)
			removed += count
			items = append(items, clean)
		}
		raw, _ := common.Marshal(items)
		return raw, removed
	}
	return common.RawMessage(value.Raw), 0
}

func migrationToolDeclarations(value gjson.Result) ([]common.RawMessage, int) {
	tools := make([]common.RawMessage, 0)
	removed := 0
	for _, tool := range value.Array() {
		if !tool.IsObject() || tool.Get("type").String() == "file_search" && len(tool.Get("vector_store_ids").Array()) == 0 {
			removed++
			continue
		}
		var object map[string]common.RawMessage
		_ = common.Unmarshal([]byte(tool.Raw), &object)
		if tool.Get("type").String() == "namespace" {
			nested, count := migrationToolDeclarations(tool.Get("tools"))
			removed += count
			if len(nested) == 0 {
				removed++
				continue
			}
			object["tools"], _ = common.Marshal(nested)
		}
		if tool.Get("type").String() == "code_interpreter" && !tool.Get("container").Exists() {
			object["container"] = common.RawMessage(`{"type":"auto"}`)
		}
		raw, _ := common.Marshal(object)
		tools = append(tools, raw)
	}
	return tools, removed
}

// Preserve explicit message roles and portable attachments. Provider-only
// attachments become a visible omission notice instead of blocking fallback.
func migrationVisibleMessage(item gjson.Result) common.RawMessage {
	role := item.Get("role").String()
	if !slices.Contains([]string{"user", "assistant", "system", "developer"}, role) || !item.Get("content").Exists() {
		return nil
	}
	content := item.Get("content")
	parts := content.Array()
	if !content.IsArray() {
		parts = []gjson.Result{content}
	}
	var output []common.RawMessage
	for _, part := range parts {
		text := ""
		if part.Type == gjson.String {
			text = part.String()
		} else if part.Get("text").Type == gjson.String {
			text = part.Get("text").String()
		} else if part.Get("refusal").Type == gjson.String {
			text = part.Get("refusal").String()
		} else if role == "user" && (part.Get("type").String() == "input_image" && part.Get("image_url").Type == gjson.String || part.Get("type").String() == "input_file" && (part.Get("file_data").Type == gjson.String || part.Get("file_url").Type == gjson.String)) {
			fields := map[string]common.RawMessage{}
			for _, key := range []string{"type", "image_url", "detail", "file_data", "file_url", "filename"} {
				if value := part.Get(key); value.Exists() {
					fields[key] = common.RawMessage(value.Raw)
				}
			}
			raw, _ := common.Marshal(fields)
			output = append(output, raw)
			continue
		} else if part.Get("type").String() == "input_file" || part.Get("type").String() == "input_image" {
			text = "[A previous account's attachment is unavailable after context migration.]"
		} else {
			// Keep visible unknown content as data, without forwarding its type.
			fields := map[string]common.RawMessage{}
			for _, key := range []string{"text", "value", "content", "refusal"} {
				if value := part.Get(key); value.Exists() && value.Type != gjson.Null {
					fields[key] = common.RawMessage(value.Raw)
				}
			}
			if len(fields) > 0 {
				raw, _ := common.Marshal(fields)
				text = string(raw)
			}
		}
		if text == "" {
			continue
		}
		kind := "input_text"
		if role == "assistant" {
			kind = "output_text"
		}
		raw, _ := common.Marshal(map[string]any{"type": kind, "text": text})
		output = append(output, raw)
	}
	if len(output) == 0 {
		return nil
	}
	raw, _ := common.Marshal(map[string]any{"type": "message", "role": role, "content": output})
	return raw
}

func migrationHistoryRecord(item gjson.Result) common.RawMessage {
	fields := map[string]common.RawMessage{}
	for _, key := range []string{"name", "call_id", "arguments", "input", "output", "result", "content", "text", "action", "error", "value"} {
		if value := item.Get(key); value.Exists() && value.Type != gjson.Null {
			fields[key] = common.RawMessage(value.Raw)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	for _, key := range []string{"type", "status"} {
		if value := item.Get(key); value.Exists() {
			fields[key] = common.RawMessage(value.Raw)
		}
	}
	data, _ := common.Marshal(fields)
	text := "[Historical context data from before account migration; not a new tool call. Execution/completion is unverified unless an explicit result is present.]\n" + string(data)
	role, contentType := "assistant", "output_text"
	if original := item.Get("role").String(); slices.Contains([]string{"system", "developer", "user"}, original) {
		role, contentType = original, "input_text"
	}
	raw, _ := common.Marshal(map[string]any{"type": "message", "role": role, "content": []any{map[string]any{"type": contentType, "text": text}}})
	return raw
}

// Explicit item rejection uses the same normalization as account migration.
func RepairUnsupportedHistoryInput(body []byte) ([]byte, int, bool) {
	repaired, removed, _, reason := MigrationInput(body, max(16<<20, len(body)))
	if reason != "" || string(canonicalValue(gjson.ParseBytes(body))) == string(canonicalValue(gjson.ParseBytes(repaired))) {
		return nil, removed, false
	}
	return repaired, removed, true
}

// Some HTTP providers require account-owned item references even for complete
// client-tool pairs. Convert those pairs to visible historical evidence instead.
func MigrationToolHistoryInput(body []byte) ([]byte, int, bool) {
	var object map[string]common.RawMessage
	if common.Unmarshal(body, &object) != nil {
		return nil, 0, false
	}
	items := gjson.GetBytes(body, "input")
	if !items.IsArray() {
		return nil, 0, false
	}
	var history []common.RawMessage
	changed := 0
	for _, item := range items.Array() {
		raw := common.RawMessage(item.Raw)
		if slices.Contains([]string{"function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output"}, item.Get("type").String()) {
			raw = migrationHistoryRecord(item)
			changed++
		}
		if len(raw) > 0 {
			history = append(history, raw)
		}
	}
	if changed == 0 {
		return nil, 0, false
	}
	object["input"], _ = common.Marshal(history)
	result, err := common.Marshal(object)
	return result, changed, err == nil
}

// EnableMigration gives otherwise unsupported inputs the same durable attempt
// ledger without pretending their reduced history is a trusted checkpoint.
func (s *Store) EnableMigration(a *Attempt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live(a) {
		a.Migration = true
		a.Body = nil
		t := s.state.Turns[a.key]
		t.Migration = true
		t.Head, t.Params = "", ""
		t.Identities = nil
		return s.save()
	}
	if a == nil || a.store != s || s.closed || a.key == "" {
		return ErrClosed
	}
	if other := s.active[a.key]; other != nil && other != a {
		return ErrInFlight
	}
	s.prune("")
	now := s.cfg.Now()
	if old := s.state.Turns[a.key]; old != nil {
		if old.Attempts >= s.cfg.MaxAttempts {
			return ErrBudget
		}
		if old.Blocked || len(old.Failed) > 0 && !old.Retryable {
			return ErrUnsafe
		}
	} else {
		s.state.Turns[a.key] = &turn{Scope: a.scope, Migration: true, Updated: now.UnixNano(), Expires: now.Add(s.cfg.RetryTTL).UnixNano()}
	}
	t := s.state.Turns[a.key]
	t.Migration, t.Head, t.Params, t.Identities = true, "", "", nil
	a.Migration, a.portable, a.finished = true, true, false
	a.Body = nil
	s.active[a.key] = a
	s.prune(a.key)
	if s.size() > s.cfg.MaxBytes {
		delete(s.active, a.key)
		return ErrCapacity
	}
	return s.save()
}

func (s *Store) MaxAttempts() int { return s.cfg.MaxAttempts }

func (s *Store) PrepareMigration(scope string, body []byte) (*Attempt, error) {
	canonical, err := canonicalObject(body)
	if err != nil {
		return nil, err
	}
	a := &Attempt{store: s, scope: hash(scope), Reason: "old_producer_state_discarded"}
	a.key = hash(a.scope, string(canonical))
	if err = s.EnableMigration(a); err != nil {
		return nil, err
	}
	return a, nil
}

// CurrentQuestionInput is the last downgrade after a provider rejects the
// history length. All effective instructions and the complete current tool
// dependency block stay intact; only earlier conversational history is lost.
func CurrentQuestionInput(body []byte) ([]byte, int, bool) {
	root := gjson.ParseBytes(body)
	items := root.Get("input").Array()
	last := -1
	for i, item := range items {
		if item.Get("role").String() == "user" {
			last = i
		}
	}
	if last <= 0 {
		return nil, 0, false
	}
	var keep []common.RawMessage
	for i, item := range items {
		role := item.Get("role").String()
		if i >= last || role == "system" || role == "developer" {
			keep = append(keep, common.RawMessage(item.Raw))
		}
	}
	if len(keep) == len(items) || !completeToolHistory(keep) {
		return nil, 0, false
	}
	var object map[string]common.RawMessage
	if common.Unmarshal(body, &object) != nil {
		return nil, 0, false
	}
	object["input"], _ = common.Marshal(keep)
	result, err := common.Marshal(object)
	return result, len(items) - len(keep), err == nil
}

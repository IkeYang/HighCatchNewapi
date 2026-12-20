package conversationrecovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
)

type BodyInspection struct {
	Markers    []string
	PreviousID string
	CacheKey   string
	Digest     string
	Opaque     bool
	Ownership  string
	ReadOnly   bool
	HasInput   bool
}

// InspectBody reads one input item at a time. Message text and attachments are
// skipped by the decoder, not retained in a second whole-request allocation.
func InspectBody(ctx context.Context, storage common.BodyStorage) (BodyInspection, error) {
	result := BodyInspection{ReadOnly: true}
	reader, err := storage.NewReader()
	if err != nil {
		return result, err
	}
	defer reader.Close()
	digest := sha256.New()
	d := common.NewJSONStreamDecoder(io.TeeReader(reader, digest))
	t, err := d.Token()
	if err != nil || fmt.Sprint(t) != "{" {
		return result, errors.New("invalid request object")
	}
	seen := map[string]bool{}
	add := func(kind, value string) {
		if value == "" {
			return
		}
		sum := sha256.Sum256([]byte(value))
		if len(result.Markers) >= 512 {
			copy(result.Markers, result.Markers[1:])
			result.Markers = result.Markers[:511]
		}
		result.Markers = append(result.Markers, kind+":"+hex.EncodeToString(sum[:]))
	}
	for d.More() {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		keyToken, e := d.Token()
		if e != nil {
			return result, e
		}
		key, ok := keyToken.(string)
		if !ok || seen[key] {
			return result, errors.New("duplicate request field")
		}
		seen[key] = true
		switch key {
		case "input":
			token, e := d.Token()
			if e != nil {
				return result, e
			}
			if text, ok := token.(string); ok {
				result.HasInput = strings.TrimSpace(text) != ""
				continue
			}
			if fmt.Sprint(token) != "[" {
				return result, errors.New("invalid input shape")
			}
			for d.More() {
				if err = ctx.Err(); err != nil {
					return result, err
				}
				var item struct {
					Type        string
					ID          string
					Encrypted   string `json:"encrypted_content"`
					Tools       common.RawMessage
					FileID      string `json:"file_id"`
					ContainerID string `json:"container_id"`
					Content     common.RawMessage
					Output      common.RawMessage
				}
				var itemRaw common.RawMessage
				if e = d.Decode(&itemRaw); e != nil {
					return result, e
				}
				parsed := gjson.ParseBytes(itemRaw)
				if !parsed.IsObject() || invalidStructure(parsed, 0) {
					return result, errors.New("invalid input item")
				}
				if e = common.Unmarshal(itemRaw, &item); e != nil {
					return result, e
				}
				if hasResource(parsed, false, 0) {
					result.Ownership = "upstream_state_resource"
				}
				if parsed.Get("encrypted_content").Exists() {
					result.Opaque = true
				}
				result.HasInput = true
				switch item.Type {
				case "reasoning", "compaction", "compaction_summary":
					result.Opaque = true
					add("encrypted", item.Encrypted)
					add("item", item.ID)
				case "item_reference":
					result.Ownership = "upstream_state_item_reference"
					add("item", item.ID)
				case "container_reference", "computer_call_output":
					result.Ownership = "upstream_state_" + item.Type
				case "additional_tools":
					if !replayableToolDeclarations(gjson.ParseBytes(item.Tools), 0) {
						result.ReadOnly = false
					}
				}
				if item.FileID != "" || item.ContainerID != "" {
					result.Ownership = "upstream_state_resource"
				}
				if hasResource(gjson.ParseBytes(item.Content), false, 0) || hasResource(gjson.ParseBytes(item.Output), false, 0) {
					result.Ownership = "upstream_state_resource"
				}
			}
			if _, e = d.Token(); e != nil {
				return result, e
			}
		case "previous_response_id", "prompt_cache_key":
			var value string
			if e = d.Decode(&value); e != nil {
				return result, e
			}
			if key == "previous_response_id" {
				result.PreviousID = value
				if value != "" {
					result.Ownership = "upstream_state_previous_response_id"
					add("response", value)
				}
			} else {
				result.CacheKey = value
			}
		case "tools":
			var value common.RawMessage
			if e = d.Decode(&value); e != nil {
				return result, e
			}
			if !replayableToolDeclarations(gjson.ParseBytes(value), 0) {
				result.ReadOnly = false
			}
		case "background":
			var value bool
			if e = d.Decode(&value); e != nil {
				return result, e
			}
			if value {
				result.ReadOnly = false
			}
		default:
			// Decode-and-discard still validates the JSON without retaining it.
			var value common.RawMessage
			if e = d.Decode(&value); e != nil {
				return result, e
			}
			if slices.Contains([]string{"conversation", "file_id", "vector_store_ids", "container_id"}, key) && string(value) != "null" && string(value) != `""` && string(value) != "[]" {
				result.Ownership = "upstream_state_" + key
			}
		}
	}
	if _, err = d.Token(); err != nil {
		return result, err
	}
	if _, err = d.Token(); err != io.EOF {
		return result, errors.New("trailing request data")
	}
	result.Digest = hex.EncodeToString(digest.Sum(nil))
	return result, nil
}

// MigrationStorage keeps large visible input on disk. It intentionally has no
// 16 MiB history crop: current and historical text survives the size boundary.
func MigrationStorage(ctx context.Context, source common.BodyStorage, maxBytes int64) (common.BodyStorage, int, int, string) {
	reader, err := source.NewReader()
	if err != nil {
		return nil, 0, 0, "body_unavailable"
	}
	defer reader.Close()
	d := common.NewJSONStreamDecoder(reader)
	token, err := d.Token()
	if err != nil || fmt.Sprint(token) != "{" {
		return nil, 0, 0, "invalid_json"
	}
	out := common.NewBodySpoolWriter(ctx, maxBytes)
	defer out.Close()
	if _, err = out.Write([]byte("{")); err != nil {
		return nil, 0, 0, "storage_unavailable"
	}
	fields := 0
	removed, level := 0, 1
	seen := map[string]bool{}
	visible := false
	var toolChoice common.RawMessage
	toolsDropped := false
	write := func(data []byte) bool { _, err = out.Write(data); return err == nil }
	for d.More() {
		if ctx.Err() != nil {
			return nil, removed, level, "cancelled"
		}
		kt, e := d.Token()
		if e != nil {
			return nil, removed, level, "invalid_json"
		}
		key, ok := kt.(string)
		if !ok || seen[key] {
			return nil, removed, level, "invalid_json"
		}
		seen[key] = true
		if key == "tool_choice" {
			if d.Decode(&toolChoice) != nil {
				return nil, removed, level, "invalid_json"
			}
			continue
		}
		// Private top-level references must never reach a replacement account.
		lowerKey := strings.ToLower(key)
		if strings.Contains(lowerKey, "encrypted") || strings.Contains(lowerKey, "ciphertext") || slices.Contains([]string{"signature", "thinking_signature", "previous_response_id", "conversation", "opaque_state", "provider_state", "turn_state", "file_id", "file_ids", "container_id", "vector_store_id", "vector_store_ids"}, lowerKey) {
			var discard common.RawMessage
			if d.Decode(&discard) != nil {
				return nil, removed, level, "invalid_json"
			}
			removed++
			continue
		}
		if fields > 0 && !write([]byte(",")) {
			return nil, removed, level, "storage_unavailable"
		}
		encoded, _ := common.Marshal(key)
		if !write(encoded) || !write([]byte(":")) {
			return nil, removed, level, "storage_unavailable"
		}
		fields++
		if key == "input" {
			token, e = d.Token()
			if e != nil {
				return nil, removed, level, "invalid_json"
			}
			if text, ok := token.(string); ok {
				encoded, _ = common.Marshal(text)
				visible = strings.TrimSpace(text) != ""
				if !write(encoded) {
					return nil, removed, level, "storage_unavailable"
				}
				continue
			}
			if fmt.Sprint(token) != "[" {
				return nil, removed, level, "invalid_json"
			}
			if !write([]byte("[")) {
				return nil, removed, level, "storage_unavailable"
			}
			count := 0
			for d.More() {
				if ctx.Err() != nil {
					return nil, removed, level, "cancelled"
				}
				var raw common.RawMessage
				if d.Decode(&raw) != nil {
					return nil, removed, level, "invalid_json"
				}
				item := gjson.ParseBytes(raw)
				if !item.IsObject() || invalidStructure(item, 0) {
					return nil, removed, level, "invalid_json"
				}
				kind := item.Get("type").String()
				if slices.Contains([]string{"reasoning", "compaction", "compaction_summary", "item_reference"}, kind) {
					removed++
					continue
				}
				role := item.Get("role").String()
				plain := true
				item.ForEach(func(k, v gjson.Result) bool {
					if !slices.Contains([]string{"type", "role", "content"}, k.String()) {
						plain = false
					}
					return plain
				})
				portableContent := item.Get("content").Type == gjson.String
				if content := item.Get("content"); content.IsArray() {
					portableContent = true
					content.ForEach(func(_, part gjson.Result) bool {
						partType := part.Get("type").String()
						if !slices.Contains([]string{"input_text", "output_text", "input_image", "input_file"}, partType) {
							portableContent = false
							return false
						}
						part.ForEach(func(k, _ gjson.Result) bool {
							if !slices.Contains([]string{"type", "text", "image_url", "detail", "file_data", "file_url", "filename"}, k.String()) {
								portableContent = false
							}
							return portableContent
						})
						return portableContent
					})
				}
				if plain && portableContent && (kind == "" || kind == "message") && slices.Contains([]string{"user", "assistant", "system", "developer"}, role) && !hasResource(item, false, 0) {
					if count > 0 && !write([]byte(",")) {
						return nil, removed, level, "storage_unavailable"
					}
					if !write(raw) {
						return nil, removed, level, "storage_unavailable"
					}
					count++
					visible = true
					continue
				}
				clean, n := discardMigrationPrivateState(item, 0)
				removed += n
				item = gjson.ParseBytes(clean)
				var normalized common.RawMessage
				if slices.Contains([]string{"function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output"}, kind) {
					// Streaming cannot retain arbitrary pending pairs. Keep their
					// entire evidence as data, never replay historical actions.
					normalized = migrationHistoryRecord(item)
					removed++
					level = 2
				} else if kind == "additional_tools" {
					tools, n := migrationToolDeclarations(item.Get("tools"))
					removed += n
					toolsDropped = toolsDropped || n > 0
					normalized, _ = common.Marshal(map[string]any{"type": "additional_tools", "role": "developer", "tools": tools})
				} else {
					normalized = migrationVisibleMessage(item)
					if len(normalized) == 0 {
						normalized = migrationHistoryRecord(item)
						removed++
						level = 2
					}
				}
				if len(normalized) == 0 {
					continue
				}
				if count > 0 && !write([]byte(",")) {
					return nil, removed, level, "storage_unavailable"
				}
				if !write(normalized) {
					return nil, removed, level, "storage_unavailable"
				}
				count++
				if kind != "additional_tools" {
					visible = true
				}
			}
			if _, err = d.Token(); err != nil {
				return nil, removed, level, "invalid_json"
			}
			if !write([]byte("]")) {
				return nil, removed, level, "storage_unavailable"
			}
		} else {
			var raw common.RawMessage
			if d.Decode(&raw) != nil {
				return nil, removed, level, "invalid_json"
			}
			if key == "tools" {
				cleaned, n := discardMigrationPrivateState(gjson.ParseBytes(raw), 0)
				removed += n
				tools, n := migrationToolDeclarations(gjson.ParseBytes(cleaned))
				removed += n
				raw, _ = common.Marshal(tools)
				toolsDropped = toolsDropped || n > 0
			} else {
				clean, n := discardMigrationPrivateState(gjson.ParseBytes(raw), 0)
				raw = clean
				removed += n
			}
			if !write(raw) {
				return nil, removed, level, "storage_unavailable"
			}
		}
	}
	if _, err = d.Token(); err != nil {
		return nil, removed, level, "invalid_json"
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, removed, level, "invalid_json"
	}
	if !visible {
		return nil, removed, level, "current_input_unavailable"
	}
	if toolsDropped && gjson.ParseBytes(toolChoice).String() != "none" {
		toolChoice = []byte("\"auto\"")
		level = max(level, 2)
	}
	if len(toolChoice) > 0 {
		if fields > 0 && !write([]byte(",")) {
			return nil, removed, level, "storage_unavailable"
		}
		if !write([]byte("\"tool_choice\":")) || !write(toolChoice) {
			return nil, removed, level, "storage_unavailable"
		}
	}
	if !write([]byte("}")) {
		return nil, removed, level, "storage_unavailable"
	}
	storage, err := out.Finish()
	if err != nil {
		return nil, removed, level, "storage_unavailable"
	}
	return storage, removed, level, ""
}

// PrepareLarge tracks retry budgets by a scoped content digest without storing
// a second large body in the checkpoint cache. The BodyStorage owns replay.
func (s *Store) PrepareLarge(scope, digest string) (*Attempt, error) {
	a := &Attempt{store: s, scope: hash(scope), Reason: "recovery_large_body_spooled", ownersVerified: true, verifiedOwners: make(map[int]string)}
	a.key = hash(a.scope, "large-body:"+digest)
	if err := s.EnableMigration(a); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if previous := s.state.Turns[a.key]; previous != nil && len(previous.Failed) > 0 {
		a.Recovery = true
		a.Excluded = slices.Clone(previous.Failed)
		a.Reason = "migration_downstream_retry"
	}
	s.mu.Unlock()
	return a, nil
}

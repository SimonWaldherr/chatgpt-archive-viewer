package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

type mappingNode struct {
	ID      string          `json:"id"`
	Parent  *string         `json:"parent"`
	Message json.RawMessage `json:"message"`
}

func parseChatGPT(object map[string]json.RawMessage, raw json.RawMessage) (model.Conversation, []string, error) {
	warnings := []string{}
	externalID := stringField(object, "conversation_id")
	if externalID == "" {
		externalID = stringField(object, "id")
	}
	if externalID == "" {
		externalID = "missing-id-" + model.Hash(raw)
		warnings = append(warnings, "Conversation has no provider ID; its content hash is used as identity")
	}
	conversation := model.Conversation{
		ID: model.StableID("conv", "chatgpt", externalID), ExternalID: externalID, Source: "chatgpt", Title: stringField(object, "title"),
		Archived: boolField(object, "is_archived"), Tags: []string{},
		Metadata: metadataWithout(object, "mapping", "title", "create_time", "update_time", "current_node"),
	}
	if conversation.Title == "" {
		conversation.Title = "Untitled conversation"
	}
	var err error
	if conversation.CreatedAt, err = timestamp(object["create_time"]); err != nil {
		return conversation, warnings, fmt.Errorf("create_time: %w", err)
	}
	if conversation.UpdatedAt, err = timestamp(object["update_time"]); err != nil {
		return conversation, warnings, fmt.Errorf("update_time: %w", err)
	}
	var mapping map[string]mappingNode
	if err := json.Unmarshal(object["mapping"], &mapping); err != nil || mapping == nil {
		return conversation, warnings, errors.New("mapping must be an object")
	}
	if len(mapping) > MaxMessages {
		return conversation, warnings, errors.New("conversation exceeds message limit")
	}
	if len(mapping) == 0 {
		return conversation, warnings, errors.New("conversation mapping is empty")
	}
	parents := make(map[string]string, len(mapping))
	for key, node := range mapping {
		if key == "" {
			return conversation, warnings, errors.New("mapping contains an empty node ID")
		}
		if node.Parent != nil {
			parents[key] = *node.Parent
		} else {
			parents[key] = ""
		}
		if parents[key] != "" {
			if _, exists := mapping[parents[key]]; !exists {
				return conversation, warnings, fmt.Errorf("node %q has missing parent %q", key, parents[key])
			}
		}
	}
	order, err := graphOrder(parents)
	if err != nil {
		return conversation, warnings, err
	}
	conversation.Messages = make([]model.Message, 0, len(mapping))
	messageByNode := map[string]int{}
	for _, key := range order {
		node := mapping[key]
		message := model.Message{ID: model.StableID("msg", conversation.ID, key), ConversationID: conversation.ID, ExternalID: key, Role: "system", Ordinal: len(conversation.Messages)}
		if parent := parents[key]; parent != "" {
			message.ParentID = model.StableID("msg", conversation.ID, parent)
		}
		if len(node.Message) > 0 && !bytes.Equal(bytes.TrimSpace(node.Message), []byte("null")) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(node.Message, &fields); err != nil || fields == nil {
				return conversation, warnings, fmt.Errorf("node %q has invalid message", key)
			}
			if actualID := stringField(fields, "id"); actualID != "" {
				message.ExternalID = actualID
			}
			var author map[string]json.RawMessage
			if fields["author"] != nil {
				_ = json.Unmarshal(fields["author"], &author)
			}
			message.Role = stringField(author, "role")
			if message.Role == "" {
				message.Role = "unknown"
			}
			if message.CreatedAt, err = timestamp(fields["create_time"]); err != nil {
				return conversation, warnings, fmt.Errorf("node %q create_time: %w", key, err)
			}
			message.Blocks = contentBlocks(fields["content"])
			message.Text = blocksText(message.Blocks)
			var metadata map[string]json.RawMessage
			_ = json.Unmarshal(fields["metadata"], &metadata)
			message.Model = stringField(metadata, "model_slug")
			if message.Model == "" {
				message.Model = stringField(metadata, "default_model_slug")
			}
			if message.Model == "" && message.Role == "assistant" {
				message.Model = stringField(object, "default_model_slug")
			}
			message.Metadata = metadataWithout(fields, "content", "author", "create_time", "id")
		}
		message.ContentHash = ContentHash(message)
		messageByNode[key] = len(conversation.Messages)
		conversation.Messages = append(conversation.Messages, message)
	}
	activeNode := stringField(object, "current_node")
	if activeNode != "" {
		if _, exists := mapping[activeNode]; !exists {
			return conversation, warnings, fmt.Errorf("current_node %q is missing from mapping", activeNode)
		}
	} else {
		isParent := map[string]bool{}
		for _, parent := range parents {
			isParent[parent] = true
		}
		// Stable fallback: newest dated leaf, then lexicographically greatest ID.
		for key := range mapping {
			if isParent[key] {
				continue
			}
			if activeNode == "" || newer(conversation.Messages[messageByNode[key]], conversation.Messages[messageByNode[activeNode]]) {
				activeNode = key
			}
		}
		warnings = append(warnings, fmt.Sprintf("Conversation %s has no current_node; selected newest leaf %s as active; all branches retained", externalID, activeNode))
	}
	conversation.ActiveNodeID = model.StableID("msg", conversation.ID, activeNode)
	for node := activeNode; node != ""; node = parents[node] {
		conversation.Messages[messageByNode[node]].Active = true
	}
	fillConversationDates(&conversation)
	return conversation, warnings, nil
}

func newer(a, b model.Message) bool {
	if a.CreatedAt != b.CreatedAt {
		ta, _ := time.Parse(time.RFC3339Nano, a.CreatedAt)
		tb, _ := time.Parse(time.RFC3339Nano, b.CreatedAt)
		if !ta.Equal(tb) {
			return ta.After(tb)
		}
	}
	return a.ID > b.ID
}

// Kahn's algorithm validates the entire graph without recursion. All branches
// receive deterministic parent-before-child ordinals, including empty roots.
func graphOrder(parents map[string]string) ([]string, error) {
	children := map[string][]string{}
	roots := []string{}
	for id, parent := range parents {
		if parent == "" {
			roots = append(roots, id)
		} else {
			if _, exists := parents[parent]; !exists {
				return nil, fmt.Errorf("node %q has missing parent %q", id, parent)
			}
			children[parent] = append(children[parent], id)
		}
	}
	sort.Strings(roots)
	for parent := range children {
		sort.Strings(children[parent])
	}
	order := make([]string, 0, len(parents))
	queue := append([]string(nil), roots...)
	for next := 0; next < len(queue); next++ {
		node := queue[next]
		order = append(order, node)
		queue = append(queue, children[node]...)
	}
	if len(order) != len(parents) {
		return nil, errors.New("conversation graph contains a cycle")
	}
	return order, nil
}

func timestamp(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || bytes.Equal(raw, []byte(`""`)) {
		return "", nil
	}
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", err
		}
		parsed, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return "", fmt.Errorf("expected RFC3339 timestamp or Unix seconds, got %q", text)
		}
		return parsed.UTC().Format(time.RFC3339Nano), nil
	}
	value, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < -62135596800 || value >= 253402300800 {
		return "", fmt.Errorf("invalid Unix timestamp %s", raw)
	}
	whole, fraction := math.Modf(value)
	return time.Unix(int64(whole), int64(math.Round(fraction*1e9))).UTC().Format(time.RFC3339Nano), nil
}

func contentBlocks(raw json.RawMessage) []model.ContentBlock {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []model.ContentBlock{{Type: "text", Text: text}}
	}
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) == nil {
		result := []model.ContentBlock{}
		for _, part := range parts {
			result = append(result, partBlocks(part)...)
		}
		return result
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil
	}
	if text := stringField(object, "text"); text != "" {
		kind := stringField(object, "content_type")
		if kind == "" {
			kind = stringField(object, "type")
		}
		if kind == "" {
			kind = "text"
		}
		return []model.ContentBlock{{Type: kind, Text: text}}
	}
	if err := json.Unmarshal(object["parts"], &parts); err == nil {
		result := []model.ContentBlock{}
		for _, part := range parts {
			result = append(result, partBlocks(part)...)
		}
		return result
	}
	return partBlocks(raw)
}

func partBlocks(raw json.RawMessage) []model.ContentBlock {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []model.ContentBlock{{Type: "text", Text: text}}
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil
	}
	kind := stringField(object, "content_type")
	if kind == "" {
		kind = stringField(object, "type")
	}
	text = stringField(object, "text")
	reference := stringField(object, "asset_pointer")
	if reference == "" {
		reference = stringField(object, "url")
	}
	name := stringField(object, "file_name")
	if name == "" {
		name = stringField(object, "filename")
	}
	mime := stringField(object, "mime_type")
	if kind == "" && text != "" {
		kind = "text"
	}
	if kind == "" {
		kind = "unknown"
	}
	if text == "" {
		switch {
		case strings.Contains(kind, "image"):
			text = "[Image]"
		case strings.Contains(kind, "audio"):
			text = "[Audio]"
		case strings.Contains(kind, "video"):
			text = "[Video]"
		case kind == "file" || kind == "document":
			text = "[Attachment]"
		}
	}
	return []model.ContentBlock{{Type: kind, Text: text, Name: name, Reference: reference, MIME: mime}}
}

func blocksText(blocks []model.ContentBlock) string {
	var parts []string
	for _, block := range blocks {
		if block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func fillConversationDates(conversation *model.Conversation) {
	var earliest, latest time.Time
	for _, message := range conversation.Messages {
		value, err := time.Parse(time.RFC3339Nano, message.CreatedAt)
		if err != nil {
			continue
		}
		if earliest.IsZero() || value.Before(earliest) {
			earliest = value
		}
		if latest.IsZero() || value.After(latest) {
			latest = value
		}
	}
	if conversation.CreatedAt == "" && !earliest.IsZero() {
		conversation.CreatedAt = earliest.Format(time.RFC3339Nano)
	}
	if conversation.UpdatedAt == "" && !latest.IsZero() {
		conversation.UpdatedAt = latest.Format(time.RFC3339Nano)
	}
	if conversation.UpdatedAt == "" {
		conversation.UpdatedAt = conversation.CreatedAt
	}
}

func parseClaude(object map[string]json.RawMessage, raw json.RawMessage) (model.Conversation, []string, error) {
	externalID := stringField(object, "uuid")
	if externalID == "" {
		externalID = stringField(object, "id")
	}
	if externalID == "" {
		externalID = "missing-id-" + model.Hash(raw)
	}
	conversation := model.Conversation{ID: model.StableID("conv", "claude", externalID), ExternalID: externalID, Source: "claude", Title: stringField(object, "name"), Tags: []string{}, Metadata: metadataWithout(object, "chat_messages")}
	if conversation.Title == "" {
		conversation.Title = "Untitled conversation"
	}
	var err error
	if conversation.CreatedAt, err = timestamp(object["created_at"]); err != nil {
		return conversation, nil, err
	}
	if conversation.UpdatedAt, err = timestamp(object["updated_at"]); err != nil {
		return conversation, nil, err
	}
	var records []map[string]json.RawMessage
	if err = json.Unmarshal(object["chat_messages"], &records); err != nil {
		return conversation, nil, errors.New("chat_messages must be an array")
	}
	if len(records) > MaxMessages {
		return conversation, nil, errors.New("conversation exceeds message limit")
	}
	seen := map[string]bool{}
	previous := ""
	for index, record := range records {
		id := stringField(record, "uuid")
		if id == "" {
			id = stringField(record, "id")
		}
		if id == "" {
			id = fmt.Sprintf("position-%d", index)
		}
		if seen[id] {
			return conversation, nil, fmt.Errorf("duplicate Claude message ID %q", id)
		}
		seen[id] = true
		message := model.Message{ID: model.StableID("msg", conversation.ID, id), ConversationID: conversation.ID, ExternalID: id, ParentID: previous, Role: stringField(record, "sender"), Text: stringField(record, "text"), Active: true, Ordinal: index, Model: stringField(record, "model"), Metadata: metadataWithout(record, "content", "text")}
		switch message.Role {
		case "human":
			message.Role = "user"
		case "":
			message.Role = "unknown"
		}
		if message.CreatedAt, err = timestamp(record["created_at"]); err != nil {
			return conversation, nil, err
		}
		message.Blocks = contentBlocks(record["content"])
		if message.Text == "" {
			message.Text = blocksText(message.Blocks)
		}
		if len(message.Blocks) == 0 && message.Text != "" {
			message.Blocks = []model.ContentBlock{{Type: "text", Text: message.Text}}
		}
		message.ContentHash = ContentHash(message)
		conversation.Messages = append(conversation.Messages, message)
		previous = message.ID
	}
	conversation.ActiveNodeID = previous
	fillConversationDates(&conversation)
	return conversation, []string{}, nil
}

func parseCanonical(object map[string]json.RawMessage, raw json.RawMessage) (model.Conversation, []string, error) {
	var conversation model.Conversation
	if err := json.Unmarshal(raw, &conversation); err != nil {
		return conversation, nil, fmt.Errorf("invalid canonical conversation: %w", err)
	}
	if conversation.Source == "" {
		conversation.Source = "generic"
	}
	canonical := strings.HasPrefix(conversation.ID, "conv_")
	externalID := conversation.ExternalID
	if externalID == "" {
		externalID = conversation.ID
	}
	warnings := []string{}
	if externalID == "" {
		externalID = "missing-id-" + model.Hash(raw)
		warnings = append(warnings, "Generic conversation has no ID; content hash used as identity")
	}
	conversation.ExternalID = externalID
	if !canonical {
		conversation.ID = model.StableID("conv", conversation.Source, externalID)
	}
	if conversation.Title == "" {
		conversation.Title = "Untitled conversation"
	}
	if conversation.Tags == nil {
		conversation.Tags = []string{}
	}
	var err error
	if conversation.CreatedAt, err = timestamp(object["created_at"]); err != nil {
		return conversation, nil, err
	}
	if conversation.UpdatedAt, err = timestamp(object["updated_at"]); err != nil {
		return conversation, nil, err
	}
	if len(conversation.Messages) > MaxMessages {
		return conversation, nil, errors.New("conversation exceeds message limit")
	}
	ids := map[string]string{}
	originalIDs := make([]string, len(conversation.Messages))
	for index := range conversation.Messages {
		message := &conversation.Messages[index]
		original := message.ID
		if original == "" {
			original = message.ExternalID
		}
		if original == "" {
			original = fmt.Sprintf("position-%d", index)
			warnings = append(warnings, fmt.Sprintf("Message %d has no ID; positional identity used", index))
		}
		if _, exists := ids[original]; exists {
			return conversation, nil, fmt.Errorf("duplicate message ID %q", original)
		}
		if canonical && message.ConversationID != "" && message.ConversationID != conversation.ID {
			return conversation, nil, errors.New("message conversation_id does not match parent conversation")
		}
		if canonical && strings.HasPrefix(message.ID, "msg_") {
			ids[original] = message.ID
		} else {
			ids[original] = model.StableID("msg", conversation.ID, original)
		}
		originalIDs[index] = original
	}
	parents := map[string]string{}
	for index := range conversation.Messages {
		message := &conversation.Messages[index]
		original := originalIDs[index]
		message.ID = ids[original]
		message.ConversationID = conversation.ID
		if message.ExternalID == "" {
			message.ExternalID = original
		}
		if message.ParentID != "" {
			normalized, exists := ids[message.ParentID]
			if !exists {
				return conversation, nil, fmt.Errorf("message %q has missing parent %q", original, message.ParentID)
			}
			message.ParentID = normalized
		} else if !canonical && index > 0 {
			message.ParentID = conversation.Messages[index-1].ID
		}
		parents[message.ID] = message.ParentID
		if message.Role == "" {
			message.Role = "user"
		}
		if message.CreatedAt != "" {
			value, _ := json.Marshal(message.CreatedAt)
			if message.CreatedAt, err = timestamp(value); err != nil {
				return conversation, nil, err
			}
		}
		if message.Text == "" {
			message.Text = blocksText(message.Blocks)
		}
		if len(message.Blocks) == 0 && message.Text != "" {
			message.Blocks = []model.ContentBlock{{Type: "text", Text: message.Text}}
		}
		message.ContentHash = ContentHash(*message)
		if !canonical {
			message.Active = true
			message.Ordinal = index
		}
	}
	if _, err = graphOrder(parents); err != nil {
		return conversation, nil, err
	}
	if conversation.ActiveNodeID != "" {
		normalized, exists := ids[conversation.ActiveNodeID]
		if !exists {
			return conversation, nil, errors.New("active_node_id is not a message in this conversation")
		}
		conversation.ActiveNodeID = normalized
	} else if !canonical && len(conversation.Messages) > 0 {
		conversation.ActiveNodeID = conversation.Messages[len(conversation.Messages)-1].ID
	}
	fillConversationDates(&conversation)
	return conversation, warnings, nil
}

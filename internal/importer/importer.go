// Package importer reads archives without executing imported HTML, JavaScript,
// prompts, or attachments. Imports retain the original bytes for provenance.
package importer

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

// Limits apply before allocation and to actual reads, not just ZIP metadata.
const MaxArchiveBytes int64 = 256 << 20
const MaxZIPEntries = 10000
const MaxConversations = 200000
const MaxMessages = 2000000

func SupportedFormats() []string {
	return []string{"chatgpt-json", "chatgpt-html", "chatgpt-zip", "claude-json", "canonical-json", "canonical-jsonl", "markdown", "text"}
}

func Read(filename string) (model.ImportBundle, error) {
	absolute, err := filepath.Abs(filename)
	if err != nil {
		return model.ImportBundle{}, err
	}
	// Read a single, regular file. No ZIP entries are ever extracted to disk.
	file, err := os.Open(absolute)
	if err != nil {
		return model.ImportBundle{}, fmt.Errorf("open import: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return model.ImportBundle{}, err
	}
	if !info.Mode().IsRegular() {
		return model.ImportBundle{}, errors.New("import requires a regular file; use --recursive for a directory")
	}
	if info.Size() > MaxArchiveBytes {
		return model.ImportBundle{}, fmt.Errorf("archive exceeds %d MiB import limit", MaxArchiveBytes>>20)
	}
	data, err := readBounded(file, MaxArchiveBytes)
	if err != nil {
		return model.ImportBundle{}, err
	}
	return Parse(data, filepath.Clean(absolute))
}

// ReadAll expands a directory deterministically and does not traverse symlinks.
// A failed file fails the operation before any bundle is handed to the caller.
func ReadAll(filename string, recursive bool) ([]model.ImportBundle, error) {
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		bundle, err := Read(filename)
		if err != nil {
			return nil, err
		}
		return []model.ImportBundle{bundle}, nil
	}
	if !recursive {
		return nil, errors.New("directory import requires --recursive")
	}
	var names []string
	err = filepath.WalkDir(filename, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if name != filename && strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".md", ".markdown", ".txt", ".json", ".jsonl", ".ndjson", ".html", ".htm", ".zip":
			names = append(names, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, errors.New("directory contains no supported import files")
	}
	var total int64
	bundles := make([]model.ImportBundle, 0, len(names))
	for _, name := range names {
		fileInfo, err := os.Stat(name)
		if err != nil {
			return nil, err
		}
		total += fileInfo.Size()
		if total > MaxArchiveBytes {
			return nil, fmt.Errorf("directory exceeds %d MiB total import limit; import files separately", MaxArchiveBytes>>20)
		}
		bundle, err := Read(name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		bundles = append(bundles, bundle)
	}
	return bundles, nil
}

func Parse(data []byte, name string) (model.ImportBundle, error) {
	bundle := model.ImportBundle{Name: name, Raw: data, Warnings: []string{}, Conversations: []model.Conversation{}}
	if len(data) == 0 {
		return bundle, errors.New("archive is empty")
	}
	if int64(len(data)) > MaxArchiveBytes {
		return bundle, fmt.Errorf("archive exceeds %d MiB import limit", MaxArchiveBytes>>20)
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".zip" || bytes.HasPrefix(data, []byte("PK\x03\x04")) || bytes.HasPrefix(data, []byte("PK\x05\x06")) {
		payload, payloadName, err := readZIP(data)
		if err != nil {
			return bundle, err
		}
		parsed, err := Parse(payload, payloadName)
		if err != nil {
			return bundle, fmt.Errorf("ZIP entry %s: %w", payloadName, err)
		}
		parsed.Name, parsed.Raw = name, data
		return parsed, nil
	}
	if !utf8.Valid(data) {
		return bundle, errors.New("import text is not valid UTF-8")
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	switch ext {
	case ".md", ".markdown", ".txt":
		bundle.Source = "markdown"
		if ext == ".txt" {
			bundle.Source = "text"
		}
		bundle.Conversations = []model.Conversation{plainConversation(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), name, bundle.Source)}
		return bundle, nil
	case ".html", ".htm":
		payload, err := extractHTML(trimmed)
		if err != nil {
			return bundle, err
		}
		trimmed = payload
	case ".jsonl", ".ndjson":
		records, err := parseJSONLines(trimmed)
		if err != nil {
			return bundle, err
		}
		return parseRecords(bundle, records)
	}
	if len(trimmed) == 0 {
		return bundle, errors.New("archive contains no data")
	}
	if trimmed[0] == '<' {
		payload, err := extractHTML(trimmed)
		if err != nil {
			return bundle, err
		}
		trimmed = payload
	}
	records, err := jsonRecords(trimmed)
	if err != nil {
		return bundle, err
	}
	return parseRecords(bundle, records)
}

func readBounded(reader io.Reader, maximum int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil {
		return nil, fmt.Errorf("read import: %w", err)
	}
	if int64(len(data)) > maximum {
		return nil, fmt.Errorf("import exceeds %d MiB size limit", maximum>>20)
	}
	return data, nil
}

func readZIP(data []byte) ([]byte, string, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, "", fmt.Errorf("invalid ZIP: %w", err)
	}
	if len(reader.File) > MaxZIPEntries {
		return nil, "", fmt.Errorf("ZIP contains more than %d entries", MaxZIPEntries)
	}
	var selected *zip.File
	priority := 10
	counts := map[int]int{}
	for _, entry := range reader.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		normalized := strings.ReplaceAll(entry.Name, "\\", "/")
		if path.IsAbs(normalized) || normalized == ".." || strings.HasPrefix(path.Clean(normalized), "../") || strings.Contains(normalized, "\x00") {
			return nil, "", fmt.Errorf("unsafe ZIP path %q", entry.Name)
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return nil, "", fmt.Errorf("ZIP symlinks are not supported: %s", entry.Name)
		}
		rank := 10
		switch strings.ToLower(path.Base(normalized)) {
		case "conversations.json":
			rank = 0
		case "chat.html":
			rank = 1
		}
		if rank == 10 {
			continue
		}
		if entry.UncompressedSize64 > uint64(MaxArchiveBytes) {
			return nil, "", errors.New("ZIP conversation payload exceeds import size limit")
		}
		counts[rank]++
		if rank < priority {
			selected, priority = entry, rank
		}
	}
	if selected == nil {
		return nil, "", errors.New("ZIP must contain conversations.json or chat.html")
	}
	if counts[priority] > 1 {
		return nil, "", errors.New("ZIP contains ambiguous duplicate conversation files")
	}
	stream, err := selected.Open()
	if err != nil {
		return nil, "", fmt.Errorf("open ZIP payload: %w", err)
	}
	defer stream.Close()
	payload, err := readBounded(stream, MaxArchiveBytes)
	return payload, selected.Name, err
}

// Extract only strict JSON following jsonData. Never evaluate a script or DOM.
// JSON decoding handles escaped quotes, nested brackets and literal closing tags.
var jsonAssignment = regexp.MustCompile(`\b(?:const|let|var)\s+jsonData\s*=\s*`)

func extractHTML(data []byte) ([]byte, error) {
	matches := jsonAssignment.FindAllIndex(data, -1)
	if len(matches) == 0 {
		return nil, errors.New("HTML contains no jsonData assignment")
	}
	for _, match := range matches {
		remaining := bytes.TrimSpace(data[match[1]:])
		if len(remaining) == 0 || remaining[0] != '[' {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(remaining))
		var result json.RawMessage
		if err := decoder.Decode(&result); err != nil {
			continue
		}
		// Strict JSON values only, not JavaScript array expressions.
		return result, nil
	}
	return nil, errors.New("HTML jsonData must be a valid JSON array; executable JavaScript is unsupported")
}

func jsonRecords(data []byte) ([]json.RawMessage, error) {
	var records []json.RawMessage
	if len(data) == 0 {
		return nil, errors.New("empty JSON document")
	}
	if data[0] == '[' {
		if err := json.Unmarshal(data, &records); err != nil {
			return nil, fmt.Errorf("invalid JSON archive: %w", err)
		}
		return records, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("invalid JSON archive: %w", err)
	}
	if object == nil {
		return nil, errors.New("JSON archive must be an array or object")
	}
	if version := stringField(object, "schema_version"); version != "" && version != model.SchemaVersion {
		return nil, fmt.Errorf("unsupported canonical schema version %q", version)
	}
	if list, ok := object["conversations"]; ok {
		if err := json.Unmarshal(list, &records); err != nil {
			return nil, errors.New("conversations must be a JSON array")
		}
		return records, nil
	}
	if _, exists := object["mapping"]; exists {
		return []json.RawMessage{append([]byte(nil), data...)}, nil
	}
	if _, exists := object["messages"]; exists {
		return []json.RawMessage{append([]byte(nil), data...)}, nil
	}
	if _, exists := object["chat_messages"]; exists {
		return []json.RawMessage{append([]byte(nil), data...)}, nil
	}
	return nil, errors.New("unrecognized JSON archive: expected conversations, mapping, messages, or chat_messages")
}

func parseJSONLines(data []byte) ([]json.RawMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), int(MaxArchiveBytes))
	records := []json.RawMessage{}
	line := 0
	for scanner.Scan() {
		line++
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		if !json.Valid(raw) {
			return nil, fmt.Errorf("invalid JSON on line %d", line)
		}
		if raw[0] != '{' {
			return nil, fmt.Errorf("JSONL line %d must be a conversation object", line)
		}
		records = append(records, append(json.RawMessage(nil), raw...))
		if len(records) > MaxConversations {
			return nil, errors.New("too many conversations")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read JSONL: %w", err)
	}
	return records, nil
}

func parseRecords(bundle model.ImportBundle, records []json.RawMessage) (model.ImportBundle, error) {
	if len(records) == 0 {
		return bundle, errors.New("archive contains no conversations")
	}
	if len(records) > MaxConversations {
		return bundle, errors.New("archive exceeds conversation limit")
	}
	seen := map[string]string{}
	messageCount := 0
	for index, record := range records {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(record, &object); err != nil || object == nil {
			return bundle, fmt.Errorf("conversation %d must be an object", index+1)
		}
		var conversation model.Conversation
		var warnings []string
		var err error
		switch {
		case object["mapping"] != nil:
			conversation, warnings, err = parseChatGPT(object, record)
		case object["chat_messages"] != nil:
			conversation, warnings, err = parseClaude(object, record)
		case object["messages"] != nil:
			conversation, warnings, err = parseCanonical(object, record)
		default:
			err = errors.New("unknown conversation format")
		}
		if err != nil {
			return bundle, fmt.Errorf("conversation %d: %w", index+1, err)
		}
		if bundle.Source == "" {
			bundle.Source = conversation.Source
		} else if bundle.Source != conversation.Source {
			bundle.Source = "mixed"
		}
		fingerprint, _ := json.Marshal(conversation)
		hash := model.Hash(fingerprint)
		if previous, exists := seen[conversation.ID]; exists {
			if previous != hash {
				return bundle, fmt.Errorf("conflicting duplicate conversation ID %q", conversation.ExternalID)
			}
			bundle.Warnings = append(bundle.Warnings, fmt.Sprintf("Skipped identical duplicate conversation %s", conversation.ExternalID))
			continue
		}
		seen[conversation.ID] = hash
		messageCount += len(conversation.Messages)
		if messageCount > MaxMessages {
			return bundle, errors.New("archive exceeds message limit")
		}
		bundle.Warnings = append(bundle.Warnings, warnings...)
		bundle.Conversations = append(bundle.Conversations, conversation)
	}
	return bundle, nil
}

func plainConversation(data []byte, name, source string) model.Conversation {
	identity := filepath.ToSlash(filepath.Clean(name))
	id := model.StableID("conv", source, identity)
	title := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "# ") {
			title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "# "))
			break
		}
	}
	if title == "" || title == "." {
		title = "Untitled document"
	}
	message := model.Message{ID: model.StableID("msg", id, "document"), ConversationID: id, ExternalID: "document", Role: "user", Text: string(data), Active: true, Blocks: []model.ContentBlock{{Type: "text", Text: string(data)}}}
	message.ContentHash = ContentHash(message)
	return model.Conversation{ID: id, ExternalID: identity, Source: source, Title: title, Tags: []string{}, ActiveNodeID: message.ID, Messages: []model.Message{message}}
}

func stringField(object map[string]json.RawMessage, key string) string {
	var value string
	_ = json.Unmarshal(object[key], &value)
	return value
}
func boolField(object map[string]json.RawMessage, key string) bool {
	var value bool
	_ = json.Unmarshal(object[key], &value)
	return value
}
func metadataWithout(object map[string]json.RawMessage, excluded ...string) json.RawMessage {
	omitted := map[string]bool{}
	for _, key := range excluded {
		omitted[key] = true
	}
	selected := map[string]json.RawMessage{}
	for key, value := range object {
		if !omitted[key] {
			selected[key] = value
		}
	}
	result, _ := json.Marshal(selected)
	return result
}

// ContentHash hashes the semantic message value, independent of importer order,
// active-branch selection and timestamps. Revision metadata is stored separately.
func ContentHash(message model.Message) string {
	value := struct {
		Role   string               `json:"role"`
		Text   string               `json:"text"`
		Blocks []model.ContentBlock `json:"blocks,omitempty"`
		Model  string               `json:"model,omitempty"`
	}{message.Role, message.Text, message.Blocks, message.Model}
	data, _ := json.Marshal(value)
	return model.Hash(data)
}

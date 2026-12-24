package service

import (
	"encoding/json"
	"strings"
)

// ExtractIntelligenceRequestMeta reads only the latest user message for text
// and images, while collecting turn counts for the classifier policy. System
// and developer instructions are never treated as user input.
func ExtractIntelligenceRequestMeta(body []byte) IntelligenceRequestMeta {
	var request map[string]any
	if json.Unmarshal(body, &request) != nil {
		return IntelligenceRequestMeta{}
	}
	if request["type"] == "response.create" {
		if response, ok := request["response"].(map[string]any); ok {
			request = response
		}
	}
	var items []any
	for _, key := range []string{"messages", "input", "contents", "prompt"} {
		value, ok := request[key]
		if !ok || value == nil {
			continue
		}
		switch v := value.(type) {
		case []any:
			items = v
		case map[string]any:
			items = []any{v}
		case string:
			items = []any{v}
		}
		if len(items) > 0 {
			break
		}
	}

	meta := IntelligenceRequestMeta{}
	var userTexts []string
	var lastUserImages []IntelligenceImage
	userTurns := 0
	for i := 0; i < len(items); i++ {
		item := items[i]
		switch v := item.(type) {
		case string:
			text := strings.TrimSpace(v)
			if text != "" {
				userTurns++
				userTexts = append(userTexts, text)
				lastUserImages = nil
			}
			meta.TotalMessages++
		case map[string]any:
			role, _ := v["role"].(string)
			role = strings.ToLower(strings.TrimSpace(role))
			if role == "" {
				typ, _ := v["type"].(string)
				if !intelligenceInputBlockType(strings.ToLower(typ)) {
					continue
				}
				// Top-level adjacent text/image blocks in Responses input
				// belong to one user message.
				groupEnd := i
				for groupEnd+1 < len(items) {
					next, ok := items[groupEnd+1].(map[string]any)
					if !ok || next["role"] != nil {
						break
					}
					nextType, _ := next["type"].(string)
					if !intelligenceInputBlockType(strings.ToLower(nextType)) {
						break
					}
					groupEnd++
				}
				var texts []string
				var images []IntelligenceImage
				for j := i; j <= groupEnd; j++ {
					if block, ok := items[j].(map[string]any); ok {
						extractIntelligenceContent(block, &texts, &images)
					}
				}
				i = groupEnd
				text := strings.TrimSpace(strings.Join(texts, " "))
				userTurns++
				userTexts = append(userTexts, text)
				lastUserImages = append([]IntelligenceImage(nil), images...)
				meta.TotalMessages++
				continue
			}
			meta.TotalMessages++
			switch role {
			case "assistant":
				meta.HasAssistant = true
			case "tool", "function", "tool_result":
				meta.HasTool = true
			case "user":
				var texts []string
				var images []IntelligenceImage
				if content, ok := v["content"]; ok {
					extractIntelligenceContent(content, &texts, &images)
				} else if text, ok := v["text"].(string); ok {
					texts = append(texts, text)
				}
				text := strings.TrimSpace(strings.Join(texts, " "))
				userTurns++
				userTexts = append(userTexts, text)
				lastUserImages = append([]IntelligenceImage(nil), images...)
			default:
				// system/developer and unknown roles do not count as user turns
			}
		}
	}

	meta.UserTurns = userTurns
	if len(userTexts) > 0 {
		for i := len(userTexts) - 1; i >= 0; i-- {
			if strings.TrimSpace(userTexts[i]) != "" {
				meta.LatestUserText = strings.TrimSpace(userTexts[i])
				if i > 0 {
					for j := i - 1; j >= 0; j-- {
						if strings.TrimSpace(userTexts[j]) != "" {
							meta.PreviousUserText = strings.TrimSpace(userTexts[j])
							break
						}
					}
				}
				break
			}
		}
	}
	if meta.LatestUserText == "" && len(meta.Images) == 0 {
		// Fallback for protocol shapes not covered above, e.g. System One.
		if text := strings.TrimSpace(intelligenceLatestUserText(request)); text != "" {
			meta.LatestUserText = text
			if userTurns == 0 {
				meta.UserTurns = 1
			}
		}
	}
	for _, text := range userTexts {
		if strings.TrimSpace(text) != "" && !intelligenceIsConversationWrapper(text) {
			meta.ConversationKey = intelligenceConversationFingerprint(text)
			break
		}
	}
	meta.Images = lastUserImages
	meta.HasImage = len(meta.Images) > 0
	meta.IsSingleTurn = meta.UserTurns <= 1 && !meta.HasAssistant && !meta.HasTool
	return meta
}

func extractIntelligenceContent(value any, texts *[]string, images *[]IntelligenceImage) {
	switch v := value.(type) {
	case string:
		if strings.TrimSpace(v) != "" {
			*texts = append(*texts, v)
		}
	case []any:
		for _, item := range v {
			extractIntelligenceContent(item, texts, images)
		}
	case map[string]any:
		typ := strings.ToLower(strings.TrimSpace(stringField(v, "type")))
		switch typ {
		case "text", "input_text", "output_text":
			if text := stringField(v, "text"); strings.TrimSpace(text) != "" {
				*texts = append(*texts, text)
			}
			return
		case "image_url":
			if img, ok := intelligenceImageFromValue(v["image_url"]); ok {
				img.Type = typ
				*images = append(*images, img)
			}
			return
		case "input_image":
			if img, ok := intelligenceImageFromValue(v["image_url"]); ok {
				img.Type = typ
				*images = append(*images, img)
			} else if fileID := strings.TrimSpace(stringField(v, "file_id")); fileID != "" {
				*images = append(*images, IntelligenceImage{FileID: fileID, Type: typ})
			}
			return
		case "image":
			if img, ok := intelligenceImageFromSource(v); ok {
				img.Type = typ
				*images = append(*images, img)
			}
			return
		}
		if content, ok := v["content"]; ok {
			extractIntelligenceContent(content, texts, images)
			return
		}
		if text := stringField(v, "text"); text != "" {
			*texts = append(*texts, text)
		}
		if img, ok := intelligenceImageFromValue(v["image_url"]); ok {
			*images = append(*images, img)
		}
	}
}

func intelligenceImageFromValue(value any) (IntelligenceImage, bool) {
	switch v := value.(type) {
	case string:
		url := strings.TrimSpace(v)
		if url == "" {
			return IntelligenceImage{}, false
		}
		return IntelligenceImage{URL: url}, true
	case map[string]any:
		if url := strings.TrimSpace(stringField(v, "url")); url != "" {
			return IntelligenceImage{URL: url}, true
		}
	}
	return IntelligenceImage{}, false
}

func intelligenceImageFromSource(v map[string]any) (IntelligenceImage, bool) {
	if img, ok := intelligenceImageFromValue(v["image_url"]); ok {
		return img, true
	}
	source, _ := v["source"].(map[string]any)
	if source == nil {
		if url := strings.TrimSpace(stringField(v, "url")); url != "" {
			return IntelligenceImage{URL: url}, true
		}
		return IntelligenceImage{}, false
	}
	if url := strings.TrimSpace(stringField(source, "url")); url != "" {
		return IntelligenceImage{URL: url}, true
	}
	if fileID := strings.TrimSpace(stringField(source, "file_id")); fileID != "" {
		return IntelligenceImage{FileID: fileID}, true
	}
	if sourceType := strings.ToLower(strings.TrimSpace(stringField(source, "type"))); sourceType == "base64" {
		data := strings.TrimSpace(stringField(source, "data"))
		mediaType := strings.TrimSpace(stringField(source, "media_type"))
		if data != "" && mediaType != "" {
			return IntelligenceImage{URL: "data:" + mediaType + ";base64," + data}, true
		}
	}
	return IntelligenceImage{}, false
}

func stringField(v map[string]any, key string) string {
	s, _ := v[key].(string)
	return s
}

func intelligenceIsConversationWrapper(text string) bool {
	s := strings.ToLower(strings.TrimSpace(text))
	if s == "" {
		return true
	}
	prefixes := []string{
		"<environment_context>", "<codex_internal_context", "<user_instructions>",
		"<developer_instructions>", "<permissions instructions>", "<turn_aborted>",
		"# agents.md instructions", "# agents.md",
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

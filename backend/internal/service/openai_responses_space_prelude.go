package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const openAIResponsesPreludeMaxFrame = 64 << 20

func openAIResponsesPreludeDelay() time.Duration {
	const minDelay, maxDelay = time.Second, 3 * time.Second
	return minDelay + rand.N(maxDelay-minDelay+time.Nanosecond)
}

// StartOpenAIResponsesSpacePrelude writes a single gateway-owned transcript
// prelude. Store=false requests can use a stable downstream response ID across
// account attempts because they do not persist that ID at the provider.
func (s *OpenAIGatewayService) StartOpenAIResponsesSpacePrelude(c *gin.Context, body []byte, model string, requestStart time.Time) (finish func(), elapsedMs *int, err error) {
	if s.cfg == nil || !s.cfg.Gateway.OpenAIResponsesSpacePrelude || !s.OpenAISchedulerGuardEnabled() ||
		c == nil || c.Request == nil || c.Request.URL == nil || c.Writer == nil ||
		!strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/responses") {
		return nil, nil, nil
	}
	clientTurnState := strings.TrimSpace(c.GetHeader(openAICodexTurnStateHeader))
	turnToken := parseOpenAICodexPreludeToken(clientTurnState)
	// An in-flight turn that already received a legacy upstream header keeps it.
	if clientTurnState != "" && turnToken == "" {
		return nil, nil, nil
	}
	fields := gjson.GetManyBytes(body, "stream", "store", "background", "previous_response_id", "conversation", "input.#(type==\"item_reference\")")
	if fields[0].Type != gjson.True || fields[1].Type != gjson.False || fields[2].Bool() ||
		fields[3].String() != "" || fields[4].Type != gjson.Null || fields[5].Exists() {
		return nil, nil, nil
	}
	// A transient text delta is incompatible with structured output parsing.
	for _, format := range gjson.GetManyBytes(body, "text.format.type", "response_format.type") {
		if format := strings.TrimSpace(format.String()); format != "" && format != "text" {
			return nil, nil, nil
		}
	}
	if _, conflict := requestmodel.ConflictingField("application/json", body); conflict {
		return nil, nil, nil
	}
	ctx := c.Request.Context()
	if remaining := time.Until(requestStart.Add(openAIResponsesPreludeDelay())); remaining > 0 {
		timer := time.NewTimer(remaining)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	writer := &openAIResponsesPreludeWriter{
		ResponseWriter: c.Writer,
		responseID:     "resp_" + uuid.NewString(),
		itemID:         "msg_" + uuid.NewString(),
		createdAt:      time.Now().Unix(),
		model:          model,
	}
	replayScope := s.openAIPreludeReplayScope(c, body)
	writer.traceCompleted = func(item gjson.Result) {
		s.rememberOpenAIResponsesPreludeReplay(c, replayScope, item)
		if openAIPromptCacheTraceEnabled(ctx) {
			logOpenAIPromptCachePreludeText(ctx, item)
		}
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	if turnToken == "" && openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) {
		turnToken = openAICodexPreludeTokenPrefix + uuid.NewString()
	}
	if turnToken != "" {
		c.Set(openAICodexPreludeTokenKey, turnToken)
		c.Header(openAICodexTurnStateHeader, turnToken)
	}
	written, err := writer.writePrelude()
	RecordOpenAIStreamKeepaliveBytes(c, written)
	if err != nil {
		return nil, nil, err
	}
	writer.ResponseWriter.Flush()
	ms := int(time.Since(requestStart).Milliseconds())
	c.Writer = writer
	return func() {
		defer func() { c.Writer = writer.ResponseWriter }()
		if c.Request.Context().Err() == nil {
			writer.finish()
		}
	}, &ms, nil
}

type openAIResponsesPreludeWriter struct {
	gin.ResponseWriter
	mu              sync.Mutex
	pending         []byte
	responseID      string
	itemID          string
	createdAt       int64
	model           string
	sequence        int64
	firstOutputSeen bool
	firstItemAdded  []byte
	mergedItemID    string
	traceCompleted  func(gjson.Result)
	terminal        bool
	writeErr        error
}

func marshalResponsesPrelude(value any) []byte {
	result, _ := json.Marshal(value)
	return result
}

func (w *openAIResponsesPreludeWriter) initialResponse() gin.H {
	return gin.H{
		"id": w.responseID, "object": "response", "created_at": w.createdAt,
		"status": "in_progress", "model": w.model, "output": []any{},
		"error": nil, "usage": nil, "background": false, "store": false,
		"instructions": nil, "metadata": gin.H{}, "parallel_tool_calls": true,
		"tool_choice": "auto", "tools": []any{}, "temperature": 1, "top_p": 1,
	}
}

func (w *openAIResponsesPreludeWriter) writePrelude() (int, error) {
	events := []struct {
		name    string
		payload gin.H
	}{
		{"response.created", gin.H{"response": w.initialResponse()}},
		{"response.in_progress", gin.H{"response": w.initialResponse()}},
		{"response.output_item.added", gin.H{"output_index": 0, "item": gin.H{
			"id": w.itemID, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{},
		}}},
		{"response.content_part.added", gin.H{"output_index": 0, "content_index": 0, "item_id": w.itemID, "part": gin.H{
			"type": "output_text", "text": "", "annotations": []any{}, "logprobs": []any{},
		}}},
		{"response.output_text.delta", gin.H{"output_index": 0, "content_index": 0, "item_id": w.itemID, "delta": " ", "logprobs": []any{}}},
	}
	var buffer bytes.Buffer
	for _, event := range events {
		event.payload["type"] = event.name
		event.payload["sequence_number"] = w.sequence
		w.sequence++
		buffer.WriteString("event: " + event.name + "\ndata: ")
		buffer.Write(marshalResponsesPrelude(event.payload))
		buffer.WriteString("\n\n")
	}
	return w.ResponseWriter.Write(buffer.Bytes())
}

func (w *openAIResponsesPreludeWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	if w.terminal {
		return len(data), nil
	}
	// Detached passthrough keepalives have their own accounting and can arrive
	// between fragments of another event.
	if bytes.Equal(data, []byte(": keepalive\n\n")) || bytes.Equal(data, []byte(":\n\n")) {
		n, err := w.ResponseWriter.Write(data)
		w.writeErr = err
		return n, err
	}
	if len(data) > openAIResponsesPreludeMaxFrame-len(w.pending) {
		w.writeErr = errors.New("Responses SSE event exceeds prelude framing limit")
		return 0, w.writeErr
	}
	w.pending = append(w.pending, data...)
	for {
		end := bytes.Index(w.pending, []byte("\n\n"))
		if end < 0 {
			break
		}
		frame := w.pending[:end]
		if err := w.writeFrame(frame); err != nil {
			w.writeErr = err
			return 0, err
		}
		w.pending = w.pending[end+2:]
	}
	if len(w.pending) == 0 {
		w.pending = nil
	}
	return len(data), nil
}

func (w *openAIResponsesPreludeWriter) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

func (w *openAIResponsesPreludeWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ResponseWriter.Flush()
}

func (w *openAIResponsesPreludeWriter) writeFrame(frame []byte) error {
	var data []byte
	eventName := ""
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		if event, ok := extractOpenAISSEEventLine(string(line)); ok {
			eventName = event
		}
		if payload, ok := extractOpenAISSEDataLine(string(line)); ok {
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, payload...)
		}
	}
	if w.terminal {
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		if err := w.forwardFirstItemAdded(); err != nil {
			return err
		}
		_, err := io.WriteString(w.ResponseWriter, "data: [DONE]\n\n")
		w.terminal = err == nil
		return err
	}
	eventName = effectiveOpenAISSEEventType(data, eventName)
	// Preserve upstream heartbeat bytes for the gateway's existing keepalive
	// accounting. They can be emitted independently of the model response.
	if eventName == "keepalive" || (len(data) == 0 && bytes.HasPrefix(frame, []byte(":"))) {
		_, err := io.WriteString(w.ResponseWriter, string(frame)+"\n\n")
		return err
	}
	if eventName == "" || !gjson.ValidBytes(data) {
		return nil
	}
	switch eventName {
	case "response.created", "response.in_progress", "response.queued":
		return nil
	case "error":
		code := gjson.GetBytes(data, "error.code").String()
		if code == "" {
			code = gjson.GetBytes(data, "code").String()
		}
		message := extractOpenAISSEErrorMessage(data)
		return w.writeFailed(code, message)
	}
	forward, err := w.matchPreludeItem(eventName, data)
	if err != nil || !forward {
		return err
	}
	return w.writeEvent(eventName, data)
}

// The provisional item can share index zero with the first upstream message if
// its first content part is text. If a tool, reasoning item, or refusal arrives
// first, keep their original order and leave the provisional item uncommitted.
func (w *openAIResponsesPreludeWriter) matchPreludeItem(eventName string, data []byte) (bool, error) {
	index := gjson.GetBytes(data, "output_index")
	item := gjson.GetBytes(data, "item")
	if len(w.firstItemAdded) != 0 {
		id := gjson.GetBytes(w.firstItemAdded, "item.id").String()
		itemID := gjson.GetBytes(data, "item_id").String()
		if eventName == "response.content_part.added" && index.Int() == 0 && itemID == id &&
			gjson.GetBytes(data, "content_index").Int() == 0 && gjson.GetBytes(data, "part.type").String() == "output_text" &&
			gjson.GetBytes(data, "part.text").String() == "" {
			w.mergedItemID = id
			w.firstItemAdded = nil
			return false, nil
		}
		if index.Exists() || item.Exists() || itemID != "" || openAIStreamEventTypeIsTerminal(eventName) {
			return true, w.forwardFirstItemAdded()
		}
	}
	if !w.firstOutputSeen && (index.Exists() || item.Exists() || gjson.GetBytes(data, "item_id").Exists()) {
		w.firstOutputSeen = true
		if eventName == "response.output_item.added" && index.Int() == 0 && item.Get("id").String() != "" &&
			item.Get("type").String() == "message" && item.Get("role").String() == "assistant" && len(item.Get("content").Array()) == 0 {
			w.firstItemAdded = data
			return false, nil
		}
	}
	return true, nil
}

func (w *openAIResponsesPreludeWriter) forwardFirstItemAdded() error {
	if len(w.firstItemAdded) == 0 {
		return nil
	}
	data := w.firstItemAdded
	w.firstItemAdded = nil
	return w.writeEvent("response.output_item.added", data)
}

func (w *openAIResponsesPreludeWriter) writeEvent(eventName string, data []byte) error {
	// Renumber only SSE events delivered on this downstream response. Each
	// provider attempt has its own sequence, ID and output index space.
	var err error
	data, err = sjson.SetBytes(data, "sequence_number", w.sequence)
	if err != nil {
		return err
	}
	if id := gjson.GetBytes(data, "response_id"); id.Type == gjson.String {
		data, err = sjson.SetBytes(data, "response_id", w.responseID)
		if err != nil {
			return err
		}
	}
	if w.mergedItemID == "" {
		if index := gjson.GetBytes(data, "output_index"); index.Type == gjson.Number || gjson.GetBytes(data, "item_id").Exists() || gjson.GetBytes(data, "item").IsObject() {
			data, err = sjson.SetBytes(data, "output_index", index.Int()+1)
			if err != nil {
				return err
			}
		}
	} else {
		for _, path := range []string{"item_id", "item.id"} {
			if gjson.GetBytes(data, path).String() == w.mergedItemID {
				data, err = sjson.SetBytes(data, path, w.itemID)
				if err != nil {
					return err
				}
			}
		}
	}
	if gjson.GetBytes(data, "response").IsObject() {
		data, err = w.rewriteResponse(data)
		if err != nil {
			return err
		}
	}
	if bytes.Contains(data, []byte("\n")) {
		var compact bytes.Buffer
		if err := json.Compact(&compact, data); err != nil {
			return err
		}
		data = compact.Bytes()
	}
	_, err = io.WriteString(w.ResponseWriter, "event: "+eventName+"\ndata: "+string(data)+"\n\n")
	if err == nil {
		w.sequence++
		w.terminal = openAIStreamEventTypeIsTerminal(eventName)
		if w.traceCompleted != nil && (eventName == "response.completed" || eventName == "response.done") {
			gjson.GetBytes(data, "response.output").ForEach(func(_, item gjson.Result) bool {
				if openAIPreludeAssistantText(item) != "" {
					w.traceCompleted(item)
					return false
				}
				return true
			})
		}
	}
	return err
}

func (w *openAIResponsesPreludeWriter) rewriteResponse(data []byte) ([]byte, error) {
	var err error
	data, err = sjson.SetBytes(data, "response.id", w.responseID)
	if err != nil {
		return nil, err
	}
	data, err = sjson.SetBytes(data, "response.created_at", w.createdAt)
	if err != nil {
		return nil, err
	}
	if w.mergedItemID != "" && gjson.GetBytes(data, "response.output.0.id").String() == w.mergedItemID {
		return sjson.SetBytes(data, "response.output.0.id", w.itemID)
	}
	return data, nil
}

func (w *openAIResponsesPreludeWriter) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.terminal || w.writeErr != nil {
		return
	}
	// The upstream scanner accepts a final data line that ends at EOF. Dispatch
	// it with an SSE blank line so clients still receive the terminal event.
	if len(w.pending) > 0 {
		if err := w.writeFrame(w.pending); err != nil || w.terminal {
			w.ResponseWriter.Flush()
			return
		}
	}
	code := gjson.GetBytes(w.pending, "error.code").String()
	message := gjson.GetBytes(w.pending, "error.message").String()
	_ = w.writeFailed(code, message)
}

func (w *openAIResponsesPreludeWriter) writeFailed(code, message string) error {
	if code == "" {
		code = "upstream_error"
	}
	if message == "" {
		message = "Upstream response ended without a terminal event"
	}
	response := w.initialResponse()
	response["status"] = "failed"
	response["error"] = gin.H{"code": code, "message": message}
	data := marshalResponsesPrelude(gin.H{"type": "response.failed", "sequence_number": w.sequence, "response": response})
	if _, err := io.WriteString(w.ResponseWriter, "event: response.failed\ndata: "+string(data)+"\n\n"); err != nil {
		return err
	}
	w.sequence++
	w.terminal = true
	w.ResponseWriter.Flush()
	return nil
}

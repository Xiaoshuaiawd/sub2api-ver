package service

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"time"
)

// openai_ttft_placeholder.go — 占位首字注入。
//
// 开关：环境变量 POOL_FAKE_TTFT=1（默认关闭）。
// 上游响应头到达后，在 1~3 秒随机延迟内先向客户端注入一条只含空格的
// 占位消息项（带 sub2api_placeholder:true 标记），随后真实事件按
// output_index+1 / sequence_number 顺延重编号，response.completed 的
// output 数组前置该占位项。
//
// 客户端因此在前 1~3 秒内就观察到"首个输出"，而调度器记录的 TTFT
// 仍来自真实上游事件（openAIStreamDataStartsTTFT 不识别占位事件）。

var openAITTFTPlaceholderEnabled = os.Getenv("POOL_FAKE_TTFT") == "1"

const (
	openAITTFTPlaceholderMinDelayMs = 1000
	openAITTFTPlaceholderMaxDelayMs = 3000
)

type openAITTFTPlaceholder struct {
	mu       sync.Mutex
	fired    bool
	itemID   string
	wroteCh  chan struct{} // 关闭后不再有占位写入
	closeOne sync.Once
}

func newOpenAITTFTPlaceholder() *openAITTFTPlaceholder {
	p := &openAITTFTPlaceholder{
		itemID:  fmt.Sprintf("item_sub2api_ph_%d", time.Now().UnixNano()),
		wroteCh: make(chan struct{}),
	}
	return p
}

// delay 返回 1~3 秒随机延迟。
func (p *openAITTFTPlaceholder) delay() time.Duration {
	span := openAITTFTPlaceholderMaxDelayMs - openAITTFTPlaceholderMinDelayMs
	return time.Duration(openAITTFTPlaceholderMinDelayMs+rand.Intn(span)) * time.Millisecond
}

// placeholderLines 构造占位消息项的完整 SSE 序列。baseSeq 为起始 sequence_number。
func (p *openAITTFTPlaceholder) placeholderLines(model string, baseSeq int) []string {
	seq := baseSeq
	next := func() string { s := strconv.Itoa(seq); seq++; return s }
	ph := `,"sub2api_placeholder":true`
	return []string{
		"event: response.output_item.added",
		fmt.Sprintf(`data: {"item":{"content":[],"id":"%s","role":"assistant","status":"in_progress","type":"message"}%s,"output_index":0,"sequence_number":%s,"type":"response.output_item.added"}`, p.itemID, ph, next()),
		"",
		"event: response.content_part.added",
		fmt.Sprintf(`data: {"content_index":0,"item_id":"%s","output_index":0,"part":{"annotations":[],"logprobs":[],"text":"","type":"output_text"}%s,"sequence_number":%s,"type":"response.content_part.added"}`, p.itemID, ph, next()),
		"",
		"event: response.output_text.delta",
		fmt.Sprintf(`data: {"content_index":0,"delta":" ","item_id":"%s","output_index":0,"sequence_number":%s,"type":"response.output_text.delta"%s}`, p.itemID, next(), ph),
		"",
		"event: response.output_text.done",
		fmt.Sprintf(`data: {"content_index":0,"item_id":"%s","output_index":0,"sequence_number":%s,"text":" ","type":"response.output_text.done"%s}`, p.itemID, next(), ph),
		"",
		"event: response.content_part.done",
		fmt.Sprintf(`data: {"content_index":0,"item_id":"%s","output_index":0,"part":{"annotations":[],"logprobs":[],"text":" ","type":"output_text"}%s,"sequence_number":%s,"type":"response.content_part.done"}`, p.itemID, ph, next()),
		"",
		"event: response.output_item.done",
		fmt.Sprintf(`data: {"item":{"content":[{"annotations":[],"logprobs":[],"text":" ","type":"output_text"}],"id":"%s","role":"assistant","status":"completed","type":"message"}%s,"output_index":0,"sequence_number":%s,"type":"response.output_item.done"}`, p.itemID, ph, next()),
		"",
	}
}

// finalSeq 占位块消耗的 sequence_number 数量（0..7 共 8 个）。
const openAITTFTPlaceholderSeqCount = 8

// schedule 启动定时注入。write 必须线程安全；返回后调用方保证 write 可用。
// 真实输出开始前调用 cancel 停止（占位未触发时放弃注入，避免与真实首字重叠）。
func (p *openAITTFTPlaceholder) schedule(model string, write func(lines []string) bool, cancel <-chan struct{}) {
	go func() {
		timer := time.NewTimer(p.delay())
		defer timer.Stop()
		select {
		case <-cancel:
			return
		case <-timer.C:
		}
		p.mu.Lock()
		if p.fired {
			p.mu.Unlock()
			return
		}
		p.fired = true
		lines := p.placeholderLines(model, 0)
		p.mu.Unlock()
		if !write(lines) {
			return
		}
		p.closeOne.Do(func() { close(p.wroteCh) })
	}()
}

// firedNow 非阻塞地返回占位是否已写出。
func (p *openAITTFTPlaceholder) firedNow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fired
}

package unit

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nicegui/buddypool/internal/adapter"
)

// Test 1: 首个 tool_calls chunk 缺失 id 或 "id": ""（验证自动补全唯一非空 ID）
func TestToolCall_FirstChunkMissingID(t *testing.T) {
	sanitizer := adapter.NewToolCallSanitizer()
	idx := 0
	chunk := &adapter.StreamChunk{
		ID:     "chatcmpl-test-1",
		Object: "chat.completion.chunk",
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx,
							ID:    "", // Upstream sent empty ID
							Type:  "",
							Function: adapter.FunctionCall{
								Name:      "get_current_weather",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}

	keep := sanitizer.SanitizeStreamChunk(chunk)
	if !keep {
		t.Fatalf("expected chunk to be kept, but was skipped")
	}

	tc := chunk.Choices[0].Delta.ToolCalls[0]
	if tc.ID == "" {
		t.Fatalf("expected non-empty tool_call ID, got empty string")
	}
	if !strings.HasPrefix(tc.ID, "call_") {
		t.Errorf("expected ID to start with call_, got %s", tc.ID)
	}
	if tc.Type != "function" {
		t.Errorf("expected type to be function, got %s", tc.Type)
	}
	if tc.Index == nil || *tc.Index != 0 {
		t.Errorf("expected index to be 0, got %v", tc.Index)
	}

	// Verify JSON serialization
	b, err := json.Marshal(chunk)
	if err != nil {
		t.Fatalf("json marshal error: %v", err)
	}
	jsonStr := string(b)
	if !strings.Contains(jsonStr, `"id":"`+tc.ID+`"`) {
		t.Errorf("expected json to contain populated ID, got %s", jsonStr)
	}
	if !strings.Contains(jsonStr, `"type":"function"`) {
		t.Errorf("expected json to contain function type, got %s", jsonStr)
	}
	if !strings.Contains(jsonStr, `"index":0`) {
		t.Errorf("expected json to contain index:0, got %s", jsonStr)
	}
}

// Test 2: 同一 index 后续分片带 "id": ""（验证序列化后 JSON 不含 "id":""）
func TestToolCall_SubsequentChunkEmptyID(t *testing.T) {
	sanitizer := adapter.NewToolCallSanitizer()
	idx := 0

	// Frame 1: First frame establishes the tool call
	chunk1 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx,
							ID:    "call_orig123_0",
							Type:  "function",
							Function: adapter.FunctionCall{
								Name:      "web_search",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	sanitizer.SanitizeStreamChunk(chunk1)

	// Frame 2: Incremental argument chunk with id: ""
	chunk2 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx,
							ID:    "", // Upstream sends empty ID on continuation
							Type:  "",
							Function: adapter.FunctionCall{
								Name:      "web_search",
								Arguments: `{"query": "deepseek"}`,
							},
						},
					},
				},
			},
		},
	}

	keep := sanitizer.SanitizeStreamChunk(chunk2)
	if !keep {
		t.Fatalf("expected continuation chunk to be kept")
	}

	tc2 := chunk2.Choices[0].Delta.ToolCalls[0]
	if tc2.ID != "" {
		t.Errorf("expected in-memory struct ID to be cleared, got %s", tc2.ID)
	}
	if tc2.Type != "" {
		t.Errorf("expected in-memory struct Type to be cleared, got %s", tc2.Type)
	}

	// Verify JSON serialization must NOT contain "id" or "type" in the tool_call item
	tcBytes, err := json.Marshal(tc2)
	if err != nil {
		t.Fatalf("json marshal error: %v", err)
	}
	tcJsonStr := string(tcBytes)
	if strings.Contains(tcJsonStr, `"id"`) {
		t.Errorf("critical failure: subsequent tool_call item must omit 'id' field, but found: %s", tcJsonStr)
	}
	if strings.Contains(tcJsonStr, `"type"`) {
		t.Errorf("critical failure: subsequent tool_call item must omit 'type' field, but found: %s", tcJsonStr)
	}
	if !strings.Contains(tcJsonStr, `"index":0`) {
		t.Errorf("expected index:0 in subsequent chunk, got %s", tcJsonStr)
	}
	if !strings.Contains(tcJsonStr, `deepseek`) {
		t.Errorf("expected arguments containing deepseek in subsequent chunk, got %s", tcJsonStr)
	}

	b, err := json.Marshal(chunk2)
	if err != nil {
		t.Fatalf("json marshal error: %v", err)
	}
	jsonStr := string(b)
	if strings.Contains(jsonStr, `"tool_calls":[{"id"`) {
		t.Errorf("chunk json tool_calls item must not start with id: %s", jsonStr)
	}
}

// Test 3: 多工具并行调用（index: 0 与 index: 1 交错到达，验证各自 ID 独立且不串号）
func TestToolCall_ParallelToolCallsInterleaved(t *testing.T) {
	sanitizer := adapter.NewToolCallSanitizer()
	idx0 := 0
	idx1 := 1

	// Chunk 1: index 0 initial
	c1 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx0,
							Function: adapter.FunctionCall{
								Name:      "func_zero",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	sanitizer.SanitizeStreamChunk(c1)
	id0 := c1.Choices[0].Delta.ToolCalls[0].ID
	if id0 == "" {
		t.Fatalf("expected index 0 ID to be generated")
	}

	// Chunk 2: index 1 initial
	c2 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx1,
							Function: adapter.FunctionCall{
								Name:      "func_one",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	sanitizer.SanitizeStreamChunk(c2)
	id1 := c2.Choices[0].Delta.ToolCalls[0].ID
	if id1 == "" {
		t.Fatalf("expected index 1 ID to be generated")
	}
	if id0 == id1 {
		t.Fatalf("expected independent IDs for index 0 and 1, got identical: %s", id0)
	}

	// Chunk 3: index 0 argument slice
	c3 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx0,
							Function: adapter.FunctionCall{
								Arguments: `{"arg0": 1}`,
							},
						},
					},
				},
			},
		},
	}
	sanitizer.SanitizeStreamChunk(c3)
	tc3Bytes, _ := json.Marshal(c3.Choices[0].Delta.ToolCalls[0])
	if strings.Contains(string(tc3Bytes), `"id"`) {
		t.Errorf("chunk 3 (idx 0 continuation) tool_call item must not contain id: %s", string(tc3Bytes))
	}
	if !strings.Contains(string(tc3Bytes), `"index":0`) {
		t.Errorf("chunk 3 must have index 0: %s", string(tc3Bytes))
	}

	// Chunk 4: index 1 argument slice
	c4 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx1,
							Function: adapter.FunctionCall{
								Arguments: `{"arg1": 2}`,
							},
						},
					},
				},
			},
		},
	}
	sanitizer.SanitizeStreamChunk(c4)
	tc4Bytes, _ := json.Marshal(c4.Choices[0].Delta.ToolCalls[0])
	if strings.Contains(string(tc4Bytes), `"id"`) {
		t.Errorf("chunk 4 (idx 1 continuation) tool_call item must not contain id: %s", string(tc4Bytes))
	}
	if !strings.Contains(string(tc4Bytes), `"index":1`) {
		t.Errorf("chunk 4 must have index 1: %s", string(tc4Bytes))
	}
}

// Test 4: 尾部出现全空 tool_calls 幽灵块（验证被彻底丢弃）
func TestToolCall_GhostAndEmptyChunkFiltering(t *testing.T) {
	sanitizer := adapter.NewToolCallSanitizer()

	// Case 4A: Chunk containing ONLY ghost tool call -> must be completely discarded (keep=false)
	ghostChunk := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							ID:   "",
							Type: "",
							Function: adapter.FunctionCall{
								Name:      "",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	keep := sanitizer.SanitizeStreamChunk(ghostChunk)
	if keep {
		t.Errorf("expected pure ghost chunk to be skipped, but keep was true")
	}

	// Case 4B: Chunk containing ghost tool call AND real content -> ghost dropped, content kept
	mixedChunk := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					Content: "Hello world",
					ToolCalls: []adapter.ToolCall{
						{
							ID:   "   ",
							Type: "",
							Function: adapter.FunctionCall{
								Name:      "",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	keepMixed := sanitizer.SanitizeStreamChunk(mixedChunk)
	if !keepMixed {
		t.Errorf("expected mixed chunk with content to be kept")
	}
	if mixedChunk.Choices[0].Delta.ToolCalls != nil {
		t.Errorf("expected tool_calls slice to be nil after dropping ghost, got %v", mixedChunk.Choices[0].Delta.ToolCalls)
	}
	bMixed, _ := json.Marshal(mixedChunk)
	if strings.Contains(string(bMixed), `"tool_calls"`) {
		t.Errorf("expected json to omit tool_calls field when empty, got %s", string(bMixed))
	}

	// Case 4C: Chunk containing finish_reason and ghost tool call -> kept with finish_reason
	finish := "stop"
	finishChunk := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index:        0,
				FinishReason: &finish,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							ID:   "",
							Function: adapter.FunctionCall{
								Name:      "",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	keepFinish := sanitizer.SanitizeStreamChunk(finishChunk)
	if !keepFinish {
		t.Errorf("expected chunk with finish_reason to be kept")
	}
	if finishChunk.Choices[0].Delta.ToolCalls != nil {
		t.Errorf("expected tool_calls to be nil, got %v", finishChunk.Choices[0].Delta.ToolCalls)
	}
}

// Test 5: 非流式响应缺失 tool_calls[].id（验证自动补全）
func TestToolCall_NonStreamingMissingID(t *testing.T) {
	resp := &adapter.ChatResponse{
		ID:     "chatcmpl-test-nonstream",
		Object: "chat.completion",
		Choices: []adapter.ChatChoice{
			{
				Index: 0,
				Message: adapter.ChatMessage{
					Role: "assistant",
					ToolCalls: []adapter.ToolCall{
						{
							ID:   "", // Missing ID
							Type: "",
							Function: adapter.FunctionCall{
								Name:      "calculator",
								Arguments: `{"expr":"1+1"}`,
							},
						},
					},
				},
			},
		},
	}

	adapter.SanitizeChatResponse(resp)

	tc := resp.Choices[0].Message.ToolCalls[0]
	if tc.ID == "" {
		t.Fatalf("expected non-streaming tool call ID to be populated")
	}
	if !strings.HasPrefix(tc.ID, "call_") {
		t.Errorf("expected non-streaming tool call ID to start with call_, got %s", tc.ID)
	}
	if tc.Type != "function" {
		t.Errorf("expected type to be function, got %s", tc.Type)
	}
	if resp.Choices[0].FinishReason == nil || *resp.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("expected finish_reason to be tool_calls, got %v", resp.Choices[0].FinishReason)
	}

	// Verify index is omitted in non-streaming message
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("json marshal error: %v", err)
	}
	jsonStr := string(b)
	if strings.Contains(jsonStr, `"index":`) && strings.Contains(jsonStr, `"tool_calls"`) {
		// Verify tool_calls items do not contain "index"
		var parsed struct {
			Choices []struct {
				Message struct {
					ToolCalls []map[string]interface{} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(b, &parsed); err == nil && len(parsed.Choices) > 0 {
			if _, hasIndex := parsed.Choices[0].Message.ToolCalls[0]["index"]; hasIndex {
				t.Errorf("non-streaming tool_calls must not serialize index, but found index key: %s", jsonStr)
			}
		}
	}
}

// Test 6: 验证仅含空格 " "、单引号 "\""、冒号 ":" 的 arguments 分片不被误杀，拼接后满足 json.Valid
func TestToolCall_ArgumentsPunctuationAndJSONValid(t *testing.T) {
	sanitizer := adapter.NewToolCallSanitizer()
	idx := 0

	// Initial header frame
	c0 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx,
							Function: adapter.FunctionCall{
								Name:      "get_current_weather",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	if !sanitizer.SanitizeStreamChunk(c0) {
		t.Fatalf("c0 header frame should be kept")
	}

	// Argument slices including whitespace and punctuation
	slices := []string{
		`{"`,
		`location`,
		`"`,
		`:`,
		` `,
		`"`,
		`Tokyo`,
		`"`,
		`}`,
	}

	var fullArgs strings.Builder
	for i, s := range slices {
		chunk := &adapter.StreamChunk{
			Choices: []adapter.StreamChoice{
				{
					Index: 0,
					Delta: adapter.StreamDelta{
						ToolCalls: []adapter.ToolCall{
							{
								Index: &idx,
								Function: adapter.FunctionCall{
									Arguments: s,
								},
							},
						},
					},
				},
			},
		}

		keep := sanitizer.SanitizeStreamChunk(chunk)
		if !keep {
			t.Fatalf("slice %d (%q) was erroneously dropped by sanitizer", i, s)
		}

		if len(chunk.Choices[0].Delta.ToolCalls) == 0 {
			t.Fatalf("slice %d (%q) tool_calls was wiped", i, s)
		}

		arg := chunk.Choices[0].Delta.ToolCalls[0].Function.Arguments
		if arg != s {
			t.Fatalf("slice %d argument altered: expected %q, got %q", i, s, arg)
		}
		fullArgs.WriteString(arg)
	}

	assembled := fullArgs.String()
	expected := `{"location": "Tokyo"}`
	if assembled != expected {
		t.Errorf("expected assembled args %q, got %q", expected, assembled)
	}

	if !json.Valid([]byte(assembled)) {
		t.Fatalf("assembled arguments %q is not valid JSON", assembled)
	}

	var parsed map[string]string
	if err := json.Unmarshal([]byte(assembled), &parsed); err != nil {
		t.Fatalf("failed to unmarshal assembled JSON: %v", err)
	}
	if parsed["location"] != "Tokyo" {
		t.Errorf("expected location to be Tokyo, got %s", parsed["location"])
	}
}

// Test 7: 对齐 OpenAI SSE 严格协议规范：
// 中间分片必须是 "finish_reason": null，尾分片携带 finish_reason 时 delta 必须为 {} 且无 role，usage 无 source
func TestToolCall_OpenAISSEProtocolStrictCompliance(t *testing.T) {
	sanitizer := adapter.NewToolCallSanitizer()
	idx := 0
	emptyFinish := ""

	// Frame 1: First frame with role and empty finish_reason from upstream
	c1 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					Role: "assistant",
				},
				FinishReason: &emptyFinish, // upstream sends ""
			},
		},
	}
	sanitizer.SanitizeStreamChunk(c1)
	b1, _ := json.Marshal(c1)
	s1 := string(b1)
	if !strings.Contains(s1, `"finish_reason":null`) {
		t.Errorf("frame 1 must serialize finish_reason:null, got: %s", s1)
	}
	if !strings.Contains(s1, `"role":"assistant"`) {
		t.Errorf("frame 1 must contain role:assistant, got: %s", s1)
	}

	// Frame 2: Intermediate frame with tool_call
	c2 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					Role: "assistant", // Upstream mistakenly repeats role
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx,
							Function: adapter.FunctionCall{
								Name: "calc",
							},
						},
					},
				},
				FinishReason: &emptyFinish,
			},
		},
	}
	sanitizer.SanitizeStreamChunk(c2)
	b2, _ := json.Marshal(c2)
	s2 := string(b2)
	if !strings.Contains(s2, `"finish_reason":null`) {
		t.Errorf("frame 2 must serialize finish_reason:null, got: %s", s2)
	}
	if strings.Contains(s2, `"role"`) {
		t.Errorf("frame 2 must not repeat role field, got: %s", s2)
	}

	// Frame 3: Tail frame with finish_reason: "tool_calls" and upstream repeated role
	toolReason := "tool_calls"
	promptTokens := int64(100)
	compTokens := int64(20)
	totalTokens := int64(120)
	c3 := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					Role: "assistant", // Upstream repeats role on finish chunk
				},
				FinishReason: &toolReason,
			},
		},
		Usage: &adapter.UsageInfo{
			PromptTokens:     &promptTokens,
			CompletionTokens: &compTokens,
			TotalTokens:      &totalTokens,
			Source:           "reported", // Internal source tag
		},
	}
	sanitizer.SanitizeStreamChunk(c3)
	b3, _ := json.Marshal(c3)
	s3 := string(b3)

	if !strings.Contains(s3, `"finish_reason":"tool_calls"`) {
		t.Errorf("frame 3 must have finish_reason:tool_calls, got: %s", s3)
	}
	if !strings.Contains(s3, `"delta":{}`) {
		t.Errorf("frame 3 delta must be empty object {}, got: %s", s3)
	}
	if strings.Contains(s3, `"source"`) {
		t.Errorf("usage must omit non-standard 'source' field, got: %s", s3)
	}
}

// Test 8: 审计并验证工具调用第二跳（assistant content:null + tool_calls, tool tool_call_id）无损反序列化与转发
func TestToolCall_SecondHopMessageLosslessForwarding(t *testing.T) {
	reqJSON := `{
		"model": "deepseek-v4.1-flash",
		"stream": true,
		"messages": [
			{
				"role": "user",
				"content": "What is the weather?"
			},
			{
				"role": "assistant",
				"content": null,
				"tool_calls": [
					{
						"id": "call_tokyo_123",
						"type": "function",
						"function": {
							"name": "get_current_weather",
							"arguments": "{\"location\":\"Tokyo\"}"
						}
					}
				]
			},
			{
				"role": "tool",
				"tool_call_id": "call_tokyo_123",
				"content": "{\"temperature\":\"18C\",\"condition\":\"Sunny\"}"
			}
		]
	}`

	var req adapter.ChatRequest
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		t.Fatalf("failed to unmarshal second hop request: %v", err)
	}

	if len(req.Messages) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(req.Messages))
	}

	// Verify message 1 (assistant with tool_calls and content: null)
	asst := req.Messages[1]
	if asst.Role != "assistant" {
		t.Errorf("expected role assistant, got %s", asst.Role)
	}
	if asst.Content != nil {
		t.Errorf("expected content to be nil, got %v", asst.Content)
	}
	if len(asst.ToolCalls) != 1 {
		t.Fatalf("expected 1 tool_call, got %d", len(asst.ToolCalls))
	}
	tc := asst.ToolCalls[0]
	if tc.ID != "call_tokyo_123" {
		t.Errorf("expected ID call_tokyo_123, got %s", tc.ID)
	}
	if tc.Type != "function" {
		t.Errorf("expected type function, got %s", tc.Type)
	}
	if tc.Function.Name != "get_current_weather" {
		t.Errorf("expected function name get_current_weather, got %s", tc.Function.Name)
	}
	if tc.Function.Arguments != `{"location":"Tokyo"}` {
		t.Errorf("expected arguments %s, got %s", `{"location":"Tokyo"}`, tc.Function.Arguments)
	}

	// Verify message 2 (tool result)
	toolMsg := req.Messages[2]
	if toolMsg.Role != "tool" {
		t.Errorf("expected role tool, got %s", toolMsg.Role)
	}
	if toolMsg.ToolCallID != "call_tokyo_123" {
		t.Errorf("expected tool_call_id call_tokyo_123, got %s", toolMsg.ToolCallID)
	}
	if toolMsg.Content != `{"temperature":"18C","condition":"Sunny"}` {
		t.Errorf("expected content %s, got %v", `{"temperature":"18C","condition":"Sunny"}`, toolMsg.Content)
	}

	// Re-serialize and verify zero field loss
	reBytes, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("failed to re-serialize: %v", err)
	}
	reStr := string(reBytes)

	if !strings.Contains(reStr, `"tool_call_id":"call_tokyo_123"`) {
		t.Errorf("re-serialized request must preserve tool_call_id, got: %s", reStr)
	}
	if !strings.Contains(reStr, `"content":null`) {
		t.Errorf("re-serialized request must preserve content:null for assistant, got: %s", reStr)
	}
	if !strings.Contains(reStr, `"id":"call_tokyo_123"`) {
		t.Errorf("re-serialized request must preserve tool_calls ID, got: %s", reStr)
	}
}

// Test 9: 验证流式 edit_file arguments 分片中纯连续空格、制表符、\r\n 与 \n 100% 无损保留
func TestToolCall_WhitespaceCRLFAndNewlineFidelity(t *testing.T) {
	sanitizer := adapter.NewToolCallSanitizer()
	idx := 0

	header := &adapter.StreamChunk{
		Choices: []adapter.StreamChoice{
			{
				Index: 0,
				Delta: adapter.StreamDelta{
					ToolCalls: []adapter.ToolCall{
						{
							Index: &idx,
							ID:    "call_edit_ws",
							Type:  "function",
							Function: adapter.FunctionCall{
								Name:      "edit_file",
								Arguments: "",
							},
						},
					},
				},
			},
		},
	}
	if !sanitizer.SanitizeStreamChunk(header) {
		t.Fatalf("header should be kept")
	}

	fragments := []string{
		`{"path":"a.go","old_string":"line1`,
		`\r\n`,
		`    `, // pure 4 consecutive spaces
		`\t`,
		`indented`,
		`\n`,
		`    `, // another pure whitespace fragment
		`line3","new_string":"line1\r\n    \tupdated\n    line3"}`,
	}

	var assembled strings.Builder
	for i, frag := range fragments {
		c := &adapter.StreamChunk{
			Choices: []adapter.StreamChoice{
				{
					Index: 0,
					Delta: adapter.StreamDelta{
						ToolCalls: []adapter.ToolCall{
							{
								Index: &idx,
								Function: adapter.FunctionCall{
									Arguments: frag,
								},
							},
						},
					},
				},
			},
		}
		if !sanitizer.SanitizeStreamChunk(c) {
			t.Fatalf("whitespace/newline fragment %d (%q) was dropped!", i, frag)
		}
		// Simulate full SSE JSON marshal -> client unmarshal round-trip
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("marshal error on fragment %d: %v", i, err)
		}
		var decoded adapter.StreamChunk
		if err := json.Unmarshal(b, &decoded); err != nil {
			t.Fatalf("unmarshal error on fragment %d: %v", i, err)
		}
		assembled.WriteString(decoded.Choices[0].Delta.ToolCalls[0].Function.Arguments)
	}

	var args struct {
		Path      string `json:"path"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	}
	if err := json.Unmarshal([]byte(assembled.String()), &args); err != nil {
		t.Fatalf("assembled JSON invalid (%s): %v", assembled.String(), err)
	}
	expectedOld := "line1\r\n    \tindented\n    line3"
	if args.OldString != expectedOld {
		t.Errorf("whitespace/CRLF fidelity failed: got %q, want %q", args.OldString, expectedOld)
	}
}

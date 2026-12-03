package adapter

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// toolCallState tracks the lifecycle of a tool call per index.
type toolCallState struct {
	index      int
	id         string
	name       string
	headerSent bool
}

// ToolCallSanitizer cleans and normalizes tool calls across streaming chunks
// and non-streaming responses, ensuring strict compliance with the OpenAI format.
type ToolCallSanitizer struct {
	mu        sync.Mutex
	states    map[int]*toolCallState
	idToIndex map[string]int
	lastIndex int
	roleSent  bool
}

// NewToolCallSanitizer creates a new sanitizer instance for a single chat completion request.
func NewToolCallSanitizer() *ToolCallSanitizer {
	return &ToolCallSanitizer{
		states:    make(map[int]*toolCallState),
		idToIndex: make(map[string]int),
	}
}

// generateToolCallID creates a unique, legal OpenAI tool_call ID (e.g. call_<hex>_<index>).
func generateToolCallID(index int) string {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), index)
	}
	return fmt.Sprintf("call_%s_%d", hex.EncodeToString(b), index)
}

// SanitizeStreamChunk normalizes tool_calls, finish_reason, and delta within a streaming chunk.
// Returns false if the chunk has become completely empty and should be skipped (not sent via SSE).
func (s *ToolCallSanitizer) SanitizeStreamChunk(chunk *StreamChunk) bool {
	if chunk == nil {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range chunk.Choices {
		choice := &chunk.Choices[i]

		// 1. Strict finish_reason normalization:
		// Upstream often sends finish_reason: "" on intermediate chunks.
		// Standard OpenAI SSE requires finish_reason: null on intermediate chunks.
		if choice.FinishReason != nil && *choice.FinishReason == "" {
			choice.FinishReason = nil
		}

		// 2. Role normalization:
		// delta.role should only be sent in the first chunk, never repeated in subsequent or tail chunks.
		if choice.Delta.Role != "" {
			if s.roleSent {
				choice.Delta.Role = ""
			} else {
				s.roleSent = true
			}
		}

		// 3. Tail frame delta normalization:
		// A chunk with a final finish_reason ("stop" / "tool_calls") must have delta: {} if no new text/tools.
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			if choice.Delta.Content == "" && choice.Delta.ReasoningContent == "" && len(choice.Delta.ToolCalls) == 0 {
				choice.Delta.Role = ""
			}
		}

		if len(choice.Delta.ToolCalls) > 0 {
			var cleaned []ToolCall

			for tcIdx, tc := range choice.Delta.ToolCalls {
				// 4. Ghost element filter: strictly check len(tc.Function.Arguments) == 0.
				// NEVER apply strings.TrimSpace to Arguments! Single spaces, quotes, and punctuation are valid JSON tokens!
				if strings.TrimSpace(tc.ID) == "" &&
					strings.TrimSpace(tc.Function.Name) == "" &&
					len(tc.Function.Arguments) == 0 {
					continue
				}

				// 5. Resolve index
				var idx int
				if tc.Index != nil {
					idx = *tc.Index
				} else if tc.ID != "" {
					if knownIdx, exists := s.idToIndex[tc.ID]; exists {
						idx = knownIdx
					} else {
						idx = len(s.states)
					}
				} else if len(s.states) > 0 {
					currSt := s.states[s.lastIndex]
					if currSt != nil && currSt.headerSent && tc.Function.Name != "" && tc.Function.Name != currSt.name {
						idx = len(s.states)
					} else {
						idx = s.lastIndex
					}
				} else {
					idx = tcIdx
				}
				s.lastIndex = idx

				idxCopy := idx
				st, exists := s.states[idx]

				if !exists {
					// First frame for this tool call index:
					// Prioritize keeping upstream ID if non-empty, otherwise synthesize call_<hex>_<index>.
					callID := strings.TrimSpace(tc.ID)
					if callID == "" {
						callID = generateToolCallID(idx)
					}

					st = &toolCallState{
						index:      idx,
						id:         callID,
						name:       tc.Function.Name,
						headerSent: true,
					}
					s.states[idx] = st
					s.idToIndex[callID] = idx
					if tc.ID != "" {
						s.idToIndex[tc.ID] = idx
					}

					tc.ID = callID
					tc.Type = "function"
					tc.Index = &idxCopy
				} else {
					// Subsequent chunk for this tool call index:
					// ID and Type MUST be empty so they are omitted in JSON serialization.
					tc.Index = &idxCopy
					tc.ID = ""
					tc.Type = ""
					if tc.Function.Name == st.name {
						tc.Function.Name = ""
					}
				}

				cleaned = append(cleaned, tc)
			}

			if len(cleaned) == 0 {
				choice.Delta.ToolCalls = nil
			} else {
				choice.Delta.ToolCalls = cleaned
			}
		}
	}

	return !s.isChunkEmpty(chunk)
}

// isChunkEmpty checks whether a chunk contains no useful data to deliver to the client.
func (s *ToolCallSanitizer) isChunkEmpty(chunk *StreamChunk) bool {
	if chunk == nil {
		return true
	}
	if chunk.Usage != nil {
		return false
	}
	for _, ch := range chunk.Choices {
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			return false
		}
		if ch.Delta.Role != "" {
			return false
		}
		if ch.Delta.Content != "" {
			return false
		}
		if ch.Delta.ReasoningContent != "" {
			return false
		}
		if len(ch.Delta.ToolCalls) > 0 {
			return false
		}
	}
	return true
}

// SanitizeChatResponse normalizes tool_calls in non-streaming responses.
func SanitizeChatResponse(resp *ChatResponse) {
	if resp == nil {
		return
	}

	for i := range resp.Choices {
		choice := &resp.Choices[i]
		if len(choice.Message.ToolCalls) > 0 {
			var cleaned []ToolCall

			for tcIdx, tc := range choice.Message.ToolCalls {
				// Drop ghost element strictly checking len(tc.Function.Arguments) == 0
				if strings.TrimSpace(tc.ID) == "" &&
					strings.TrimSpace(tc.Function.Name) == "" &&
					len(tc.Function.Arguments) == 0 {
					continue
				}

				idx := tcIdx
				if tc.Index != nil {
					idx = *tc.Index
				}

				// Prioritize upstream non-empty ID
				callID := strings.TrimSpace(tc.ID)
				if callID == "" {
					callID = generateToolCallID(idx)
				}
				tc.ID = callID
				if tc.Type == "" {
					tc.Type = "function"
				}
				// In non-streaming message.tool_calls, index should be omitted
				tc.Index = nil

				cleaned = append(cleaned, tc)
			}

			if len(cleaned) == 0 {
				choice.Message.ToolCalls = nil
			} else {
				choice.Message.ToolCalls = cleaned
				if choice.FinishReason == nil || *choice.FinishReason == "" || *choice.FinishReason == "stop" {
					toolReason := "tool_calls"
					choice.FinishReason = &toolReason
				}
			}
		}
	}
}

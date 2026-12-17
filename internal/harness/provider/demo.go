package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// ScriptedTurn is one deterministic assistant turn for the demo provider.
// It uses the same shape as a model response normalized by the harness.
type ScriptedTurn struct {
	Content   string     `json:"content,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
}

// DemoClient replays scripted assistant turns without contacting a model API.
// It lets people explore the harness, policy, and tool adapters with no API
// key and no model cost. Usage figures are synthetic and allowance is zero.
type DemoClient struct {
	mu    sync.Mutex
	turns []ScriptedTurn
	next  int
}

// NewDemoClient returns a provider that replays turns in order. The turns are
// copied so callers cannot mutate them after construction.
func NewDemoClient(turns []ScriptedTurn) *DemoClient {
	cp := make([]ScriptedTurn, len(turns))
	for i, turn := range turns {
		cp[i] = ScriptedTurn{
			Content:   turn.Content,
			ToolCalls: append([]ToolCall(nil), turn.ToolCalls...),
		}
	}
	return &DemoClient{turns: cp}
}

// Chat returns the next scripted turn. Synthetic usage is reported per turn
// for transcript/budget visibility; no OpenCode Go allowance is consumed.
func (c *DemoClient) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c == nil {
		return nil, errors.New("demo provider: nil client")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next >= len(c.turns) {
		return nil, fmt.Errorf("demo provider: scripted turns exhausted after %d turn(s); add a final assistant turn", len(c.turns))
	}
	turn := c.turns[c.next]
	c.next++
	if strings.TrimSpace(turn.Content) == "" && len(turn.ToolCalls) == 0 {
		return nil, fmt.Errorf("demo provider: scripted turn %d is empty", c.next)
	}
	calls := make([]ToolCall, len(turn.ToolCalls))
	copy(calls, turn.ToolCalls)
	for i := range calls {
		if strings.TrimSpace(calls[i].ID) == "" {
			calls[i].ID = fmt.Sprintf("demo_call_%d_%d", c.next, i+1)
		}
	}
	finish := "stop"
	if len(calls) > 0 {
		finish = "tool_calls"
	}
	return &ChatResponse{
		Message:      Message{Role: "assistant", Content: turn.Content, ToolCalls: calls},
		FinishReason: finish,
		Usage: Usage{
			PromptTokens:     100,
			CompletionTokens: 20,
			TotalTokens:      120,
			Cost:             0,
			Allowance:        0,
			HasAllowance:     false,
		},
	}, nil
}

var _ Client = (*DemoClient)(nil)

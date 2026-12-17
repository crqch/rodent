package provider

import (
	"context"
	"strings"
	"testing"
)

func TestDemoClientReplaysTurnsDeterministically(t *testing.T) {
	turns := []ScriptedTurn{
		{ToolCalls: []ToolCall{{ID: "c1", Name: "web_search", Arguments: `{"input":"rust"}`}}},
		{Content: "Demo done."},
	}
	client := NewDemoClient(turns)
	// Mutating the source after construction must not affect the replay.
	turns[0].ToolCalls[0].Name = "mutated"

	first, err := client.Chat(context.Background(), ChatRequest{Model: "ignored", SessionID: "ses_test"})
	if err != nil {
		t.Fatalf("first chat: %v", err)
	}
	if first.FinishReason != "tool_calls" || first.Message.Role != "assistant" || len(first.Message.ToolCalls) != 1 {
		t.Fatalf("first response = %+v", first)
	}
	tc := first.Message.ToolCalls[0]
	if tc.ID != "c1" || tc.Name != "web_search" || tc.Arguments != `{"input":"rust"}` {
		t.Fatalf("first tool call = %+v", tc)
	}
	if first.Usage.TotalTokens != 120 || first.Usage.PromptTokens != 100 || first.Usage.CompletionTokens != 20 || first.Usage.HasAllowance {
		t.Fatalf("synthetic usage = %+v", first.Usage)
	}

	second, err := client.Chat(context.Background(), ChatRequest{})
	if err != nil {
		t.Fatalf("second chat: %v", err)
	}
	if second.FinishReason != "stop" || second.Message.Content != "Demo done." || len(second.Message.ToolCalls) != 0 {
		t.Fatalf("second response = %+v", second)
	}

	if _, err := client.Chat(context.Background(), ChatRequest{}); err == nil || !strings.Contains(err.Error(), "exhausted") {
		t.Fatalf("exhausted error = %v", err)
	}
}

func TestDemoClientGeneratesMissingToolCallIDsAndRejectsEmptyTurns(t *testing.T) {
	client := NewDemoClient([]ScriptedTurn{{ToolCalls: []ToolCall{{Name: "echo", Arguments: `{}`}}}})
	resp, err := client.Chat(context.Background(), ChatRequest{})
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if got := resp.Message.ToolCalls[0].ID; got != "demo_call_1_1" {
		t.Fatalf("generated tool call id = %q", got)
	}

	empty := NewDemoClient([]ScriptedTurn{{}})
	if _, err := empty.Chat(context.Background(), ChatRequest{}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty turn error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewDemoClient([]ScriptedTurn{{Content: "unused"}}).Chat(ctx, ChatRequest{}); err == nil {
		t.Fatal("canceled context should fail")
	}
}

package engine_test

import (
	"errors"
	"testing"

	"github.com/crqch/rodent/internal/engine"
)

func TestPendingCapEvictsOldest(t *testing.T) {
	e, _ := newTestEngine(t)
	first, err := e.Authorize("scout", "web.search", engine.TraceOptions{Payload: "first"})
	if err != nil || !first.Allowed {
		t.Fatalf("first authorize: %+v err=%v", first, err)
	}
	lastID := first.FlowID
	for i := 1; i < engine.MaxPending+5; i++ {
		auth, err := e.Authorize("scout", "web.search", engine.TraceOptions{Payload: "more"})
		if err != nil || !auth.Allowed {
			t.Fatalf("authorize %d: %+v err=%v", i, auth, err)
		}
		lastID = auth.FlowID
	}
	if len(e.State.Runtime.Pending) != engine.MaxPending {
		t.Fatalf("pending len = %d, want %d", len(e.State.Runtime.Pending), engine.MaxPending)
	}
	if _, err := e.Complete(&engine.Authorization{FlowID: first.FlowID, Allowed: true}, engine.Completion{Response: "late"}); !errors.Is(err, engine.ErrPendingNotFound) {
		t.Fatalf("oldest pending should have been evicted, got %v", err)
	}
	last := e.State.Runtime.Pending[len(e.State.Runtime.Pending)-1]
	if last.FlowID != lastID {
		t.Fatalf("newest pending flow = %q, want %q", last.FlowID, lastID)
	}
	if _, err := e.Complete(&engine.Authorization{FlowID: last.FlowID, Allowed: true}, engine.Completion{Response: "ok", BytesResp: 2}); err != nil {
		t.Fatalf("complete newest: %v", err)
	}
}

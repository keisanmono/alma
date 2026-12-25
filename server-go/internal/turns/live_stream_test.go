package turns

import (
	"encoding/json"
	"testing"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/internal/jsonx"
)

func TestTrackerEmitsStreamEpochAndPartIndex(t *testing.T) {
	tr := &tracker{epoch: "go-turn-1"}
	ds := tr.deltas("m1", "t1", []ai.UIMessagePart{
		{Type: "reasoning", Text: "plan", State: "streaming"},
		{Type: "text", Text: "hi", State: "streaming"},
	})
	if len(ds) != 2 {
		t.Fatalf("len(deltas) = %d, want 2", len(ds))
	}
	for i, raw := range ds {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("unmarshal delta %d: %v", i, err)
		}
		if m["type"] != "part_add" {
			t.Fatalf("delta %d type = %v, want part_add", i, m["type"])
		}
		if m["streamEpoch"] != "go-turn-1" {
			t.Fatalf("delta %d streamEpoch = %v, want go-turn-1", i, m["streamEpoch"])
		}
		if idx, ok := m["partIndex"].(float64); !ok || int(idx) != i {
			t.Fatalf("delta %d partIndex = %v, want %d", i, m["partIndex"], i)
		}
	}
}

func TestOverlayLiveMessagesReplacesPartsAndSetsWatermark(t *testing.T) {
	r := &Runner{}
	r.setLiveMsg("t1", "m1", "go-turn-7", 12, []ai.UIMessagePart{
		{Type: "text", Text: "streamed ahead", State: "streaming"},
	})
	parsed, err := jsonx.Parse([]byte(`{
		"id": "t1",
		"messages": [
			{"id": "m1", "threadId": "t1", "message": {"id": "u1", "role": "assistant", "parts": [{"type": "text", "text": "stale db"}]}, "metadata": {"slotId": "s1"}}
		]
	}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	thread := parsed.(*jsonx.Object)
	r.OverlayLiveMessages("t1", thread)

	var out struct {
		Messages []struct {
			Message struct {
				Parts []struct {
					Type  string `json:"type"`
					Text  string `json:"text"`
					State string `json:"state"`
				} `json:"parts"`
			} `json:"message"`
			Metadata struct {
				SlotID      string `json:"slotId"`
				StreamEpoch string `json:"streamEpoch"`
				StreamSeq   int64  `json:"streamSeq"`
			} `json:"metadata"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(jsonx.Marshal(thread), &out); err != nil {
		t.Fatalf("unmarshal overlaid thread: %v", err)
	}
	got := out.Messages[0]
	if got.Metadata.SlotID != "s1" || got.Metadata.StreamEpoch != "go-turn-7" || got.Metadata.StreamSeq != 12 {
		t.Fatalf("unexpected metadata: %+v", got.Metadata)
	}
	if len(got.Message.Parts) != 1 || got.Message.Parts[0].Text != "streamed ahead" {
		t.Fatalf("unexpected parts: %+v", got.Message.Parts)
	}
	// Clearing with a mismatched epoch leaves the newer stream intact.
	r.clearLiveMsg("m1", "go-turn-6")
	if len(r.liveMessagesForThread("t1")) != 1 {
		t.Fatal("clearLiveMsg dropped entry for different epoch")
	}
	r.clearLiveMsg("m1", "go-turn-7")
	if len(r.liveMessagesForThread("t1")) != 0 {
		t.Fatal("clearLiveMsg did not drop matching epoch")
	}
}

func TestOverlayLiveMessagesMaterializesRawMessage(t *testing.T) {
	r := &Runner{}
	r.setLiveMsg("t1", "m1", "go-turn-9", 4, []ai.UIMessagePart{
		{Type: "text", Text: "live raw overlay", State: "streaming"},
	})
	row := jsonx.NewObject()
	row.Set("id", "m1")
	row.Set("threadId", "t1")
	row.Set("message", jsonx.Raw(`{"id":"u1","role":"assistant","parts":[{"type":"text","text":"stale"}]}`))
	meta := jsonx.NewObject()
	meta.Set("slotId", "s1")
	row.Set("metadata", meta)
	thread := jsonx.NewObject()
	thread.Set("id", "t1")
	thread.Set("messages", []any{row})

	if !r.OverlayLiveMessages("t1", thread) {
		t.Fatal("OverlayLiveMessages returned false for jsonx.Raw row")
	}
	if _, ok := row.Val("message").(*jsonx.Object); !ok {
		t.Fatalf("row message was not materialized to *jsonx.Object: %T", row.Val("message"))
	}

	var out struct {
		Messages []struct {
			Message struct {
				Parts []struct {
					Type  string `json:"type"`
					Text  string `json:"text"`
					State string `json:"state"`
				} `json:"parts"`
			} `json:"message"`
			Metadata struct {
				SlotID      string `json:"slotId"`
				StreamEpoch string `json:"streamEpoch"`
				StreamSeq   int64  `json:"streamSeq"`
			} `json:"metadata"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(jsonx.Marshal(thread), &out); err != nil {
		t.Fatalf("unmarshal overlaid thread: %v", err)
	}
	got := out.Messages[0]
	if got.Metadata.SlotID != "s1" || got.Metadata.StreamEpoch != "go-turn-9" || got.Metadata.StreamSeq != 4 {
		t.Fatalf("unexpected metadata: %+v", got.Metadata)
	}
	if len(got.Message.Parts) != 1 || got.Message.Parts[0].Text != "live raw overlay" {
		t.Fatalf("unexpected parts: %+v", got.Message.Parts)
	}
}

func TestSubagentStreamBuffersOutOfOrderDeltasAndDedupesPartAdd(t *testing.T) {
	r := &Runner{}
	s := r.newSubagentStream(subagentStreamCtx{
		ThreadID:          "t1",
		TaskID:            "task1",
		ParentMessageID:   "pm1",
		ParentToolCallID:  "tc1",
		SubagentMessageID: "sm1",
	}, "", false)
	s.live = true
	s.parts = []any{}
	r.subStreams.Store("sm1", s)

	d1 := jsjson.Obj("type", "part_add", "seq", float64(1), "partIndex", float64(0), "part", jsjson.Obj("type", "text", "text", "A", "state", "streaming"))
	d3 := jsjson.Obj("type", "text_append", "seq", float64(3), "partIndex", float64(0), "text", "C")
	d2 := jsjson.Obj("type", "text_append", "seq", float64(2), "partIndex", float64(0), "text", "B")
	dup := jsjson.Obj("type", "part_add", "seq", float64(4), "partIndex", float64(0), "part", jsjson.Obj("type", "text", "text", "DUP", "state", "streaming"))

	s.Delta([]any{d1})
	s.Delta([]any{d3})
	if s.lastSeq != 1 {
		t.Fatalf("lastSeq with gap = %v, want 1", s.lastSeq)
	}
	s.Delta([]any{d2, dup})
	if s.lastSeq != 4 {
		t.Fatalf("lastSeq after drain = %v, want 4", s.lastSeq)
	}
	if len(s.parts) != 1 {
		t.Fatalf("len(parts) = %d, want 1 (duplicate part_add ignored)", len(s.parts))
	}
	if got := s.parts[0].(*jsjson.Object).GetString("text"); got != "ABC" {
		t.Fatalf("text = %q, want ABC", got)
	}
}

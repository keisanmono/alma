package turns

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/internal/jsonx"
)

// liveMsgState tracks the latest in-memory streamed parts and exact tracker
// watermark (epoch, seq) for one active assistant row. Read-only GET thread
// handlers overlay it onto throttled SQLite rows so clients resyncing from a
// dropped WebSocket delta start from an exact sequence boundary rather than
// guessing progress from text lengths.
type liveMsgState struct {
	mu       sync.RWMutex
	threadID string
	epoch    string
	seq      int64
	parts    []ai.UIMessagePart
}

func (r *Runner) nextStreamEpoch(turnID string) string {
	n := r.liveEpoch.Add(1)
	if turnID != "" {
		return fmt.Sprintf("go-%s-%d", turnID, n)
	}
	return fmt.Sprintf("go-%d", n)
}

func (r *Runner) setLiveMsg(threadID, messageID, epoch string, seq int64, parts []ai.UIMessagePart) {
	if r == nil || threadID == "" || messageID == "" || epoch == "" {
		return
	}
	copied := append([]ai.UIMessagePart(nil), parts...)
	v, _ := r.liveMsgs.LoadOrStore(messageID, &liveMsgState{})
	st := v.(*liveMsgState)
	st.mu.Lock()
	if st.epoch == epoch && seq < st.seq {
		st.mu.Unlock()
		return
	}
	st.threadID = threadID
	st.epoch = epoch
	st.seq = seq
	st.parts = copied
	st.mu.Unlock()
}

func (r *Runner) clearLiveMsg(messageID, epoch string) {
	if r == nil || messageID == "" {
		return
	}
	v, ok := r.liveMsgs.Load(messageID)
	if !ok {
		return
	}
	st := v.(*liveMsgState)
	st.mu.RLock()
	match := epoch == "" || st.epoch == epoch
	st.mu.RUnlock()
	if match {
		r.liveMsgs.CompareAndDelete(messageID, v)
	}
}

type liveMsgSnap struct {
	epoch string
	seq   int64
	parts []ai.UIMessagePart
}

func (r *Runner) liveMessagesForThread(threadID string) map[string]liveMsgSnap {
	if r == nil || threadID == "" {
		return nil
	}
	var out map[string]liveMsgSnap
	r.liveMsgs.Range(func(k, v any) bool {
		st := v.(*liveMsgState)
		st.mu.RLock()
		if st.threadID == threadID && st.epoch != "" {
			if out == nil {
				out = map[string]liveMsgSnap{}
			}
			out[k.(string)] = liveMsgSnap{
				epoch: st.epoch,
				seq:   st.seq,
				parts: append([]ai.UIMessagePart(nil), st.parts...),
			}
		}
		st.mu.RUnlock()
		return true
	})
	return out
}

// OverlayLiveMessages splices active in-memory assistant parts and their exact
// (streamEpoch, streamSeq) watermarks into a serialized GET /api/threads/:id
// payload without modifying SQLite, reporting whether any row was modified.
func (r *Runner) OverlayLiveMessages(threadID string, thread *jsonx.Object) bool {
	if r == nil || thread == nil {
		return false
	}
	live := r.liveMessagesForThread(threadID)
	if len(live) == 0 {
		return false
	}
	msgs, ok := thread.Val("messages").([]any)
	if !ok || len(msgs) == 0 {
		return false
	}
	changed := false
	for _, item := range msgs {
		row, ok := item.(*jsonx.Object)
		if !ok {
			continue
		}
		id, _ := row.Val("id").(string)
		snap, ok := live[id]
		if !ok {
			continue
		}
		msgObj, ok := row.Val("message").(*jsonx.Object)
		if !ok {
			rawMsg, isRaw := row.Val("message").(jsonx.Raw)
			if !isRaw {
				continue
			}
			parsedMsg, err := jsonx.Parse([]byte(rawMsg))
			if err != nil {
				continue
			}
			msgObj, ok = parsedMsg.(*jsonx.Object)
			if !ok {
				continue
			}
			row.Set("message", msgObj)
		}
		raw, err := json.Marshal(snap.parts)
		if err != nil {
			continue
		}
		parsed, err := jsonx.Parse(raw)
		if err != nil {
			continue
		}
		if arr, ok := parsed.([]any); ok {
			msgObj.Set("parts", arr)
		} else {
			msgObj.Set("parts", []any{})
		}
		meta, ok := row.Val("metadata").(*jsonx.Object)
		if !ok || meta == nil {
			meta = jsonx.NewObject()
			row.Set("metadata", meta)
		}
		meta.Set("streamEpoch", snap.epoch)
		meta.Set("streamSeq", snap.seq)
		changed = true
	}
	return changed
}

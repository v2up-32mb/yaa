package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/v2up-32mb/yaa/internal/session"
)

// handleSSEEvents 实现 GET /api/v1/sessions/:id/events（SSE 订阅）。
// 文档协议：text/event-stream，每 15s ": heartbeat"，业务帧 `event: conversation\ndata: <json>\n\n`。
// 支持 Last-Event-ID 请求头：客户端断线重连时从上次收到的位置续传。
func (s *Server) handleSSEEvents(w http.ResponseWriter, r *http.Request, sp SessionProvider, sessionID string) {
	s.mu.Lock()
	sm := s.sessionMgr
	s.mu.Unlock()
	if sm == nil {
		s.writeError(w, r, http.StatusServiceUnavailable, 50301, "runtime not ready")
		return
	}

	// 预校验 Session 存在；同时暴露错误映射符合 session rest 路径。
	if _, err := sp.Get(r.Context(), sessionID); err != nil {
		s.writeSessionError(w, r, err)
		return
	}

	h, err := sm.Hub(sessionID)
	if err != nil {
		s.writeSessionError(w, r, err)
		return
	}

	// 解析 Last-Event-ID （断线重连续传用）。
	var fromSeq uint64
	if lastID := r.Header.Get("Last-Event-ID"); lastID != "" {
		if v, err2 := strconv.ParseUint(lastID, 10, 64); err2 == nil {
			fromSeq = v
		}
	}

	sub := h.Subscribe()
	defer h.Unsubscribe(sub)

	// SSE 响应头
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, ok := w.(http.Flusher)
	if !ok {
		flusher = noopFlusher{}
	}
	// 立即 flush，让客户端 Read 响应头 begun body 并开始读 events。
	flusher.Flush()

	enc := json.NewEncoder(w)

	// 发送初始 id: <currentSeq>，让客户端知道当前进度。
	_, _ = fmt.Fprintf(w, "id: %d\n\n", h.CurrentSeq())
	flusher.Flush()

	// 如果有 Last-Event-ID，先重放缺失帧。
	if fromSeq > 0 {
		for _, bf := range h.ReplaySince(fromSeq) {
			frame, ok2 := sseFrameFromEvent(bf.Event)
			if !ok2 {
				continue
			}
			_, _ = fmt.Fprintf(w, "id: %d\n", bf.Seq)
			_, _ = w.Write([]byte("event: conversation\n"))
			_, _ = w.Write([]byte("data: "))
			_ = enc.Encode(frame)
			_, _ = w.Write([]byte("\n"))
			flusher.Flush()
		}
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	events := sub.Events()
	done := r.Context().Done()

	for {
		select {
		case ev, open := <-events:
			if !open {
				return
			}
			frame, ok2 := sseFrameFromEvent(ev)
			if !ok2 {
				continue
			}
			// 写 id: <currentSeq> 然后处理 SSE 帧。
			_, _ = fmt.Fprintf(w, "id: %d\n", h.CurrentSeq())
			_, _ = w.Write([]byte("event: conversation\n"))
			_, _ = w.Write([]byte("data: "))
			_ = enc.Encode(frame)
			_, _ = w.Write([]byte("\n"))
			flusher.Flush()
			// session_end 帧为订阅终止终态；写完即退出来保证客户端不再等待。
			if frame.Type == "session_end" {
				return
			}
		case <-ticker.C:
			_, _ = w.Write([]byte(": heartbeat\n\n"))
			flusher.Flush()
		case <-done:
			return
		}
	}
}

// sseFrameFromEvent 将任意 Hub 事件转换为 ConversationFrame。
// 第二个返回值为 false 表示该事件不需要发送给客户端。
func sseFrameFromEvent(ev any) (ConversationFrame, bool) {
	switch e := ev.(type) {
	case ConversationFrame:
		return e, true
	case *session.SessionEndEvent:
		return sessionEndToFrame(e), true
	case session.SessionStateEvent:
		return ConversationFrame{
			Type: "session_event",
			Event: &SessionEventView{
				Type:      "state_changed",
				SessionID: e.SessionID,
				AgentID:   e.AgentID,
				Data: map[string]any{
					"old_state": e.OldState,
					"new_state": e.NewState,
				},
				OccurredAt: e.OccurredAt,
			},
		}, true
	default:
		return ConversationFrame{}, false
	}
}

// noopFlusher 在 ResponseWriter 不实现 http.Flusher 时兜底。
type noopFlusher struct{}

func (noopFlusher) Flush() {}

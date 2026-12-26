package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	sseKeepAliveInterval = 20 * time.Second
	// Cap concurrent browser SSE streams per client IP well below HTTP/1.1's
	// 6-connections-per-origin browser limit so lingering/multi-tab SSE streams
	// can never stall tab navigations or HTMX actions.
	maxBrowserSSEPerIP = 3
)

// handleSSE streams real-time job, book, proposal, and operation events using
// Server-Sent Events (consumed natively by HTMX hx-ext="sse" and the TUI).
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAPIError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	connCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	if strings.Contains(r.UserAgent(), "Mozilla/") {
		unregister := s.registerBrowserSSE(sseClientIP(r.RemoteAddr), cancel)
		defer unregister()
	}

	events, unsubscribe := s.bus.Subscribe(64)
	defer unsubscribe()

	// Send an initial comment immediately so clients see the open stream without delay.
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	ticker := time.NewTicker(sseKeepAliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-connCtx.Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case evt, open := <-events:
			if !open {
				return
			}
			data, err := json.Marshal(evt)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", evt.ID, evt.Type, data)
			flusher.Flush()
		}
	}
}

func (s *Server) registerBrowserSSE(ip string, cancel context.CancelFunc) func() {
	var evicted []context.CancelFunc

	s.sseMu.Lock()
	if s.sseByIP == nil {
		s.sseByIP = make(map[string][]*sseClientConn)
	}
	s.sseNextID++
	connID := s.sseNextID
	list := append(s.sseByIP[ip], &sseClientConn{id: connID, cancel: cancel})
	for len(list) > maxBrowserSSEPerIP {
		evicted = append(evicted, list[0].cancel)
		list = list[1:]
	}
	s.sseByIP[ip] = list
	s.sseMu.Unlock()

	for _, fn := range evicted {
		fn()
	}

	return func() {
		s.sseMu.Lock()
		defer s.sseMu.Unlock()
		cur := s.sseByIP[ip]
		for i, c := range cur {
			if c.id == connID {
				cur = append(cur[:i], cur[i+1:]...)
				break
			}
		}
		if len(cur) == 0 {
			delete(s.sseByIP, ip)
		} else {
			s.sseByIP[ip] = cur
		}
	}
}

func sseClientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(remoteAddr)
}

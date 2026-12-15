package api

import (
	"airclip/server/internal/protocol"
	"net/http"
)

func (s *Server) handleOutgoing(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("device_id")
	if !protocol.IsSafeID(id) {
		w.WriteHeader(400)
		return
	}
	writeJSON(w, 200, map[string]any{"items": s.offline.OutgoingFor(id)})
}
func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("device_id")
	if !protocol.IsSafeID(id) {
		w.WriteHeader(400)
		return
	}
	m, ok := s.offline.Revoke(r.PathValue("transfer_id"), id)
	if !ok {
		w.WriteHeader(404)
		return
	}
	s.controls.exchange(taskKey(m), "send", "cancelled")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

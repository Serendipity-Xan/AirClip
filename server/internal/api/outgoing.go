package api

import (
	"net/http"

	"airclip/server/internal/protocol"
	"airclip/server/internal/store"
)

func (s *Server) handleOutgoing(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("device_id")
	if !protocol.IsSafeID(id) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid or missing device_id")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.offline.OutgoingFor(id)})
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("device_id")
	if !protocol.IsSafeID(id) {
		writeError(w, http.StatusBadRequest, protocol.ErrCodeBadRequest, "invalid or missing device_id")
		return
	}
	m, err := s.offline.Revoke(r.PathValue("transfer_id"), id)
	if err == store.ErrOfflineInProgress {
		writeError(w, http.StatusConflict, protocol.ErrCodeTransferInProgress, "transfer is already being pulled")
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, protocol.ErrCodeTransferNotFound, "transfer not found")
		return
	}
	s.controls.exchange(taskKey(m), "send", "cancelled")
	writeJSON(w, http.StatusOK, protocol.AckResponse{OK: true})
}

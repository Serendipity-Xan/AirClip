//go:build !darwin

package main

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"context"
)

// Keep host-side helper tests buildable without enabling Darwin persistence.
func (a *engine) startLAN(cert *lan.CertBundle, agg *macReceiver) (*lan.Server, error) {
	return lan.StartServer(a.store.Get().LANPort, cert, a.store.Get, agg, a.store)
}
func pauseLAN(*lan.Server) {}
func (a *engine) sendLANFile(ctx context.Context, s *sender.Sender, p protocol.DeviceInfo, req command, _ config.Config, _ *lanAttempt) (sender.PushResult, error) {
	if req.LANResume != "" {
		return sender.PushResult{}, errLegacyLAN
	}
	return s.SendSelectedFiles(ctx, p, req.Paths, protocol.SyncSourceShare, req.approved)
}

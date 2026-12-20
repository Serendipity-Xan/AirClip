package main

import (
	"crypto/rand"
	"errors"
	"slices"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

func historyLifetime(days int) time.Duration {
	if days <= 0 {
		days = config.DefaultCacheRetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

func (h *journal) expired(e entry, now time.Time) bool {
	// There is no safe timestamp to infer for undated legacy file entries.
	return e.expiredOnDiskError || (!e.At.IsZero() || e.TextID != "") && !now.Before(e.At.Add(h.lifetime))
}

// Read the latest committed value under the journal lock. Concurrent settings
// listeners may arrive out of order. A failed config save never triggers them.
func (h *journal) maintain(store *config.Store, now time.Time, onlyChanged bool) error {
	h.Lock()
	defer h.Unlock()
	lifetime := historyLifetime(store.Get().CacheRetentionDays)
	if onlyChanged && h.lifetime == lifetime {
		return nil
	}
	if lifetime > h.lifetime && h.lifetime > 0 {
		// Extending retention must not revive text already due between scans.
		h.expireLocked(now)
		transfer.ExpireFailures(now.Add(-h.lifetime))
	}
	h.lifetime = lifetime
	if h.cleanupPending {
		h.sweepOrphans()
	}
	h.expireLocked(now)
	transfer.ExpireFailures(now.Add(-lifetime))
	if h.warning != "" {
		return errors.New(h.warning)
	}
	if h.cleanupPending {
		return errBodyCleanup
	}
	return nil
}

func (h *journal) pruneAfterSave(store *config.Store, cache *receiver.Staging) error {
	now := time.Now()
	historyErr := h.maintain(store, now, false)
	limits := store.Get()
	_, cacheErr := cache.PruneStaging(limits.CacheRetentionDays, limits.CacheMaxMB, now)
	if cacheErr != nil || historyErr != nil {
		return errors.New("设置已保存，缓存或历史记录未能全部清理，请检查目录权限和可用空间")
	}
	return nil
}

type cleanupReview struct {
	token    string
	version  int64
	failures []string
	received []lan.ReceiveCard
}

func reviewReceived(inbox receiveInbox) []lan.ReceiveCard {
	if inbox == nil {
		return nil
	}
	return inbox.ReceiveCards()
}

func (h *journal) review(inbox receiveInbox) (objectMap, error) {
	h.Lock()
	defer h.Unlock()
	if h.unreadable {
		return nil, errors.New("历史文件无法读取，未清除任何记录或任务")
	}
	r := &cleanupReview{token: rand.Text(), version: h.version, failures: transfer.FailureIDs(), received: reviewReceived(inbox)}
	h.pendingReview = r
	return objectMap{"token": r.token, "count": len(h.entries), "failed": len(r.failures), "received": len(r.received), "pending": h.cleanupPending}, nil
}

func (h *journal) clearReviewed(token string, inbox receiveInbox) error {
	h.Lock()
	defer h.Unlock()
	r := h.pendingReview
	if r == nil || r.token != token || r.version != h.version || !slices.Equal(r.failures, transfer.FailureIDs()) || !slices.Equal(r.received, reviewReceived(inbox)) {
		return errors.New("记录或任务已变化，请重新点击清除历史")
	}
	h.pendingReview = nil
	if h.cleanupPending {
		h.sweepOrphans()
	}
	if err := h.clearLocked(r.version); err != nil {
		return err
	}
	// The history index must commit before giving up any retry. Never hold
	// the registry mutex across filesystem work or network cleanup.
	var partial error
	if err := transfer.DismissFailures(r.failures); err != nil {
		partial = errors.New("收发记录已清除，任务状态已变化，未清除失败任务，请重新核对")
	}
	if inbox != nil {
		if err := inbox.DismissReceiveCards(r.received, false); err != nil {
			partial = errors.Join(partial, errors.New("清除未全部完成，请核对剩余记录"), err)
		}
	}
	if h.cleanupPending {
		return errors.Join(partial, errBodyCleanup)
	}
	return partial
}

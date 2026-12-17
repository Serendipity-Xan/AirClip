package main

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/tray"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Each UI owns its last explicit refresh. A selection cannot be applied to
// another group, server or a new list, even if a transfer ID is reused.
type outbox struct {
	mu             sync.Mutex
	version        uint64
	server, device string
	generation     uint64
	items          []tray.PendingFile
}

func (o *outbox) load(ctx context.Context, store *config.Store, id string) ([]tray.PendingFile, error) {
	cfg := store.Network()
	o.mu.Lock()
	if id != "" {
		valid := false
		if o.generation == cfg.GroupGeneration && cfg.DeviceID == o.device && cfg.ServerURL == o.server {
			for _, item := range o.items {
				if item.ID == id && !item.InFlight && (item.Expires == 0 || item.Expires > time.Now().Unix()) {
					valid = true
					break
				}
			}
		}
		if !valid || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
			o.mu.Unlock()
			return nil, errors.New("项目已失效或正在领取，请刷新列表")
		}
	}
	o.version++
	v := o.version
	o.items = nil
	o.mu.Unlock()
	items, err := pendingFiles(ctx, cfg, id)
	o.mu.Lock()
	defer o.mu.Unlock()
	current := store.Network()
	if err != nil {
		return nil, err
	}
	if o.version != v || current.GroupGeneration != cfg.GroupGeneration || current.ServerURL != cfg.ServerURL || current.DeviceID != cfg.DeviceID || current.Token != cfg.Token {
		return nil, errors.New("连接或列表已更改，请刷新")
	}
	o.server, o.device, o.generation, o.items = cfg.ServerURL, cfg.DeviceID, cfg.GroupGeneration, items
	return items, nil
}

func pendingFiles(ctx context.Context, cfg config.Config, id string) ([]tray.PendingFile, error) {
	if cfg.ServerURL == "" || cfg.Token == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	call := func(method, suffix string) (*http.Response, error) {
		req, e := http.NewRequestWithContext(ctx, method, cfg.ServerURL+"/api/v1/relay/outgoing"+suffix+"?device_id="+url.QueryEscape(cfg.DeviceID), nil)
		if e != nil {
			return nil, e
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		client := http.Client{Transport: directhttp.Client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, e := client.Do(req)
		if e != nil {
			return nil, e
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return nil, errors.New("暂存请求失败")
		}
		return resp, nil
	}
	if id != "" {
		r, e := call("DELETE", "/"+url.PathEscape(id))
		if e != nil {
			return nil, e
		}
		var ack struct{ OK bool }
		err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&ack)
		r.Body.Close()
		if err != nil || !ack.OK {
			return nil, errors.New("撤回结果未确认，请刷新")
		}
	}
	resp, e := call("GET", "")
	if e != nil {
		return nil, e
	}
	defer resp.Body.Close()
	var items struct{ Items []tray.PendingFile }
	e = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&items)
	return items.Items, e
}

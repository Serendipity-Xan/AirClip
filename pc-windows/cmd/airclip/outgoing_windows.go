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
	"time"
)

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
		resp, e := directhttp.Client.Do(req)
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
		r.Body.Close()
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

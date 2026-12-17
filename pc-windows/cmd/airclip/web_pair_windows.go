package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"html/template"
	"net"
	"net/http"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/qr"
)

// The old settings server also served /pair from the saved configuration.
// Keep the browser entry read-only and use the same live URI as the desktop.
type webPair struct {
	store *config.Store
	addrs func() []string
	fp    string

	mu     sync.Mutex
	server *http.Server
	link   string
	closed bool
}

func newWebPair(store *config.Store, addrs func() []string, fp string) *webPair {
	return &webPair{store: store, addrs: addrs, fp: fp}
}

func (p *webPair) uri() string {
	lan := ""
	if addrs := p.addrs(); len(addrs) > 0 {
		lan = addrs[0]
	}
	return qr.BuildPairURI(p.store.Network(), lan, p.fp)
}

func (p *webPair) PairURL() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", http.ErrServerClosed
	}
	if p.server != nil {
		return p.link, nil
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	host, key := ln.Addr().String(), rand.Text()
	p.link = "http://" + host + "/pair?k=" + key
	p.server = &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			if r.Method != http.MethodGet || r.Host != host || r.URL.Path != "/pair" || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("k")), []byte(key)) != 1 {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			uri := p.uri()
			png, err := qr.EncodePNG(uri, 300)
			if err != nil {
				http.Error(w, "配对码生成失败", http.StatusInternalServerError)
				return
			}
			nonce := rand.Text()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'nonce-"+nonce+"'; frame-ancestors 'none'; base-uri 'none'")
			_ = pairPage.Execute(w, struct {
				URI, Nonce string
				Image      template.URL
			}{uri, nonce, template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))})
		}),
	}
	go p.server.Serve(ln)
	return p.link, nil
}

func (p *webPair) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	srv := p.server
	p.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

var pairPage = template.Must(template.New("pair").Parse(`<!doctype html>
<html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>AirClip 手机扫码配对</title><style>
body{color:#f8fafc;background:#0f172a;font:15px/1.6 'Microsoft YaHei UI',sans-serif;margin:5vh auto;padding:16px;max-width:480px}
main{background:#1e293b;border-radius:16px;padding:24px;overflow-wrap:anywhere}h1{font-size:22px;margin:0}
img{display:block;margin:auto;max-width:100%;border-radius:12px}p{color:#cbd5e1}div{display:flex;gap:8px}
input,button{padding:10px;border:0;border-radius:8px}input{min-width:0;flex:1}button{color:white;background:#4f46e5;cursor:pointer}
</style><main><h1>AirClip 手机扫码配对</h1><p>请用手机 AirClip 扫码。二维码和链接包含共享密钥，请勿分享。更改连接设置后请刷新本页。</p>
<img src="{{.Image}}" alt="配对二维码"><p id="details"></p>
<div><input aria-label="配对链接" id="pairUri" readonly value="{{.URI}}"><button id="copy">复制链接</button></div></main>
<script nonce="{{.Nonce}}">
const field = document.getElementById('pairUri'), params = new URL(field.value).searchParams;
const server = params.get('url'), lan = params.get('lan');
document.getElementById('details').innerText = [params.get('target_name') + ' · ' + params.get('target_id'),
  server || '纯局域网', lan || '未检测到局域网地址', 'TLS 指纹 ' + params.get('fp')].join('\n');
document.getElementById('copy').onclick = async function () {
  field.select();
  try { await navigator.clipboard.writeText(field.value); this.textContent = '已复制'; }
  catch { this.textContent = '请按 Ctrl+C'; }
};
</script></html>`))

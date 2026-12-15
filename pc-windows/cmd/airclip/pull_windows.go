package main

import (
	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"context"
	"errors"
	"log"
	"os"
)

func checkClipboardFiles(files []string) error {
	if len(files) == 0 {
		return errors.New("剪贴板没有文件")
	}
	for _, path := range files {
		info, err := os.Lstat(path)
		if err != nil {
			return errors.New("有文件不可读，整批未发送")
		}
		if !info.Mode().IsRegular() {
			return errors.New("暂不支持文件夹或链接，整批未发送")
		}
	}
	return nil
}
func sendDirectSnapshot(out *sender.Sender, peers []protocol.DeviceInfo, id string, c clipboard.Content) {
	for _, peer := range peers {
		if peer.DeviceID != id {
			continue
		}
		var err error
		if c.Kind == clipboard.ContentText {
			_, err = out.SendText(context.Background(), peer, c.Text, protocol.SyncSourceClipboard)
		} else {
			_, err = out.SendImageBytes(context.Background(), peer, "", c.PNGBytes, protocol.SyncSourceClipboard)
		}
		if err != nil {
			log.Printf("clipboard direct: %v", err)
		}
		return
	}
}

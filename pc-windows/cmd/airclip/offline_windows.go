package main

import "airclip/pc-windows/internal/tray"

func showNoOnlineDevices() { tray.ShowNoOnlineDevices("AirClip 发送失败") }
func showNoPullDevices()   { tray.ShowNoOnlineDevices("AirClip 拉取失败") }

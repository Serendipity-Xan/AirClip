"""Run the reviewed B5 fixtures without production discovery or external STUN."""

import json
import os
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]

# An empty STUN list alone still enumerates LAN addresses (including a UDP
# route lookup). Use a test build overlay, not a setting in the shipped helper.
# Stop on source drift rather than silently running the normal network code.
EDITS = {
    'lan/server.go': [
        ('"0.0.0.0:%d"', '"127.0.0.1:%d"'),
        ('"0.0.0.0:0"', '"127.0.0.1:0"'),
    ],
    'lan/discovery.go': [
        ('targets := discoveryTargetAddrs(port, hints)', 'var targets []*net.UDPAddr'),
        ('net.ListenPacket("udp4", ":0")', 'net.ListenPacket("udp4", "127.0.0.1:0")'),
        ('net.ListenPacket("udp4", listenAddr)', 'net.ListenPacket("udp4", "127.0.0.1:0")'),
    ],
    'lan/netif.go': [
        ('func ListLocalIPv4s() []string {',
         'func ListLocalIPv4s() []string { return []string{"127.0.0.1"} }\n'
         'func unusedLocalIPv4s() []string {'),
    ],
    'p2p/stun.go': [
        ('if stunServers == nil {\n\t\tstunServers = DefaultSTUNServers\n\t}', 'stunServers = nil'),
    ],
    'p2p/tunnel.go': [
        ('net.ListenUDP("udp", nil)', 'net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127,0,0,1)})'),
        ('!ip.IsGlobalUnicast() && !ip.IsLoopback()', '!ip.IsLoopback()'),
    ],
}


def overlay(tmp):
    files = {}
    for name, edits in EDITS.items():
        src = ROOT / 'pc-windows/internal' / name
        text = src.read_text()
        for old, new in edits:
            if text.count(old) != 1:
                raise SystemExit(f'Review loopback overlay: {name}: {old}')
            text = text.replace(old, new)
        dst = tmp / src.name
        dst.write_text(text)
        files[str(src)] = str(dst)
    path = tmp / 'overlay.json'
    path.write_text(json.dumps({'Replace': files}))
    return path


def run(tmp):
    env = os.environ.copy()
    for key in ('AIRCLIP_TEST_MAC_HOME', 'AIRCLIP_ANDROID_TEST_CP', 'HTTP_PROXY', 'HTTPS_PROXY', 'http_proxy', 'https_proxy'):
        env.pop(key, None)
    env.update(GOPROXY='off', GOTOOLCHAIN='local', GOENV='off', GOSUMDB='off', GOWORK='off',
               GOFLAGS='-mod=readonly -buildvcs=false')
    env.setdefault('GOMODCACHE', str(Path(env.get('GOPATH') or Path.home() / 'go') / 'pkg/mod'))
    server = tmp / 'airclip-server'
    env.update(HOME=str(tmp), TMPDIR=str(tmp), GOCACHE=str(tmp / 'cache'), AIRCLIP_RELAY_TEST=str(server))
    test = ['go', 'test', '-race', '-shuffle=on', '-count=1', '-v', f'-overlay={overlay(tmp)}']
    subprocess.run(['go', 'build', '-o', server, './cmd/airclip-server'], cwd=ROOT / 'server', env=env, check=True)
    cases = (
        'MacNetworkEndToEnd|MacRouteControls|MacNoWANFallbackWithServerEnabled|DisconnectedLANDelivery|LANRoundTrip|'
        'MacDirectBothWays|DirectSignalAdmission|DirectChoice|DirectWaitAfterFailedLANProbe|DirectConsentEndToEnd|'
        'SessionRelayDelivery|LiveRelayLostReceiptEndToEnd|StoragePermitEndToEnd|ManualOfflineDelivery|'
        'StorageRequiresCurrentChoice|StorageTimeoutAndLANRecovery|StorageExplicitSingleUse|EarlyOfflineCommit|'
        'ItemReceiptIsNotDelivery|ReceiptGroupABA|RemoteClipboardLive|RemoteClipboardDirectOnly|RemoteClipboardFiles|'
        'PushReceipt|CompleteReceipt|StorageV1Commit|StorageOnlineNegotiation|StorageOnlineResume|'
        'P2PFileEndReceipt|UnconfirmedLANDoesNotReplay|WindowsReceiptBoundToAutomaticClaim|'
        'WindowsSameTransferIDAfterServerSwitch|WindowsPendingBeforeRead|SessionReceiptFollowsPublication|'
        'SessionV2InterruptedChunkAndLostReceipt'
    )
    subprocess.run(test + ['-run', f'^Test({cases})$', './cmd/airclip-mac', './internal/sender', './internal/relay'],
                   cwd=ROOT / 'pc-windows', env=env, check=True)


if __name__ == '__main__':
    with tempfile.TemporaryDirectory(dir=ROOT, prefix='.relay-loopback-') as directory:
        run(Path(directory))

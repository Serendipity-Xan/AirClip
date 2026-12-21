"""Exercise the packaged helper only against generated, disposable test data."""
import base64
import hashlib
import json
import secrets
import signal
import subprocess
import sys
import tempfile
from pathlib import Path


def timeout(*_):
    raise TimeoutError('Missing preview startup state or pairing response')


def launch(helper, version, support, inbox, legacy):
    with subprocess.Popen([helper, str(support)], cwd=support.parent, stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE, text=True) as core:
        try:
            signal.alarm(20)
            default_dir = inbox.parent / 'unused' if legacy else inbox
            print(json.dumps({'op': 'init', 'dir': str(default_dir)}), file=core.stdin, flush=True)
            started = requested = False
            for line in core.stdout:
                frame = json.loads(line)
                event = frame.get('event')
                if event in ('state', 'network', 'devices') and {'qr', 'token', 'uri'} & frame.keys():
                    raise RuntimeError('Unexpected pairing material in snapshot')
                if event == 'state':
                    if (frame.get('version') != version or frame.get('dir') != str(inbox)
                            or frame.get('auto') != (not legacy)):
                        raise RuntimeError('Unexpected helper version or preferences')
                    started = True
                if event == 'network' and started and not requested:
                    request = {'op': 'pairQR', 'session': frame['session'], 'groupEpoch': frame['groupEpoch']}
                    print(json.dumps(request), file=core.stdin, flush=True)
                    requested = True
                if event == 'pairQR' and requested:
                    if not base64.b64decode(frame['qr'], validate=True).startswith(b'\x89PNG\r\n\x1a\n'):
                        raise RuntimeError('Missing pairing PNG')
                    break
            else:
                raise RuntimeError('Helper exited before returning pairing state')
            core.stdin.close()
            if core.wait(timeout=10) != 0:
                raise RuntimeError('Helper failed on EOF')
        finally:
            signal.alarm(0)
            if core.poll() is None:
                core.kill()


def exercise(helper, version, legacy):
    with tempfile.TemporaryDirectory() as root:
        support, inbox = Path(root, 'support'), Path(root, 'downloads')
        support.mkdir()
        inbox.mkdir()
        config = support / 'config.json'
        sample = inbox / 'sample.txt'
        sample.write_bytes(b'AirClip preview fixture')
        digest = hashlib.sha256(sample.read_bytes()).digest()
        # v1.6.0 JSON keys; no real profile, token or network endpoint.
        expected = {}
        if legacy:
            expected = {'device_id': 'mac-' + secrets.token_hex(4), 'device_name': 'Fixture',
                        'token': secrets.token_urlsafe(24), 'receive_dir': str(inbox),
                        'default_target_id': 'win-test', 'joined_group': True,
                        'pinned_devices': {'win-test': True}, 'disable_clipboard_write': True,
                        'routes': {'win-test': {'name': 'Test desktop', 'mask': 1, 'rev': 1}}}
            config.write_text(json.dumps(expected))
        for _ in range(2):
            launch(helper, version, support, inbox, legacy)
            actual = json.loads(config.read_text())
            if not actual.get('device_id') or not actual.get('token') or not actual.get('send_lan_only'):
                raise RuntimeError('Missing identity or unsafe initial routing')
            if not expected:
                expected = {k: actual[k] for k in ('device_id', 'token', 'receive_dir')}
            if any(actual.get(k) != v for k, v in expected.items()):
                raise RuntimeError('Preferences or identity changed on startup')
            if hashlib.sha256(sample.read_bytes()).digest() != digest:
                raise RuntimeError('Sample inbox file changed')


if __name__ == '__main__':
    signal.signal(signal.SIGALRM, timeout)
    for old in (False, True):
        exercise(sys.argv[1], sys.argv[2], old)
    print('Verified packaged helper: clean profile, synthetic v1.6.0 migration, restart and pairing state')

"""Package a single offline document so WebKit needs no file subrequests."""
import base64
import hashlib
import sys
from pathlib import Path


root = Path(__file__).resolve().parents[1] / 'pc-windows'
src = root / 'cmd' / 'airclip'
page = (src / 'mac.html').read_text(encoding='utf-8')
for stem in ('desktop_shared', 'mac'):
    css = (src / (stem + '.css')).read_text(encoding='utf-8')
    page = page.replace(f'<link rel="stylesheet" href="{stem}.css">', f'<style>{css}</style>')
    page = page.replace(f'<script defer src="{stem}.js"></script>', '')
script = '\n'.join((src / name).read_text(encoding='utf-8') for name in ('desktop_shared.js', 'mac.js'))
if '</script' in script.lower():
    raise ValueError('Unexpected script end tag')
digest = base64.b64encode(hashlib.sha256(script.encode()).digest()).decode()
icon = base64.b64encode((root / 'assets' / 'airclip-256.png').read_bytes()).decode()
page = page.replace('src="airclip-256.png"', f'src="data:image/png;base64,{icon}"')
page = page.replace("img-src 'self'", 'img-src data:').replace("script-src 'self'", f"script-src 'sha256-{digest}'")
page = page.replace('</body>', f'<script>{script}</script></body>')
if page.count('<script>') != 1 or 'script defer' in page or 'rel="stylesheet"' in page:
    raise ValueError('Unexpected desktop HTML template')
Path(sys.argv[1]).write_bytes(page.encode())

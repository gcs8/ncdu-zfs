"""Run python3 docs/screenshots.py from the repo root on Linux.

Rendered with Go 1.26.12, tmux 3.4, Python 3.12.3, Pillow 10.2.0 and
DejaVu Sans Mono. Only the bundled synthetic replay is used.
"""

import os
from pathlib import Path
import re
import subprocess
import tempfile
import time

from PIL import Image, ImageDraw, ImageFont


OUTPUT = Path(__file__).parent / 'images'
FONT = '/usr/share/fonts/truetype/dejavu/DejaVuSansMono'
FONTS = [ImageFont.truetype(FONT + suffix + '.ttf', 15) for suffix in ('', '-Bold')]
BG, FG = '#101822', '#e0e8f0'
COLORS = {31: '#ff8383', 32: '#8dd9a1', 33: '#ffd37b', 34: '#7eb2ff',
          35: '#d4a4ff', 36: '#64ddea', 37: FG, 39: FG}


def render(name, text):
    """Render the SGR attributes used by the default terminal theme."""
    lines = text.splitlines()
    image = Image.new('RGB', (120 * 9 + 32, len(lines) * 18 + 28), BG)
    draw = ImageDraw.Draw(image)
    color, bold, dim, reverse = FG, False, False, False
    for row, line in enumerate(lines):
        x, y = 16, 14 + 18 * row
        for i, part in enumerate(re.split(r'\033\[([0-9;]*)m', line)):
            if i % 2:
                for code in map(int, part.split(';')):
                    if code == 0:
                        color, bold, dim, reverse = FG, False, False, False
                    elif code == 1:
                        bold = True
                    elif code == 2:
                        dim = True
                    elif code == 7:
                        reverse = True
                    else:
                        color = COLORS[code]
                continue
            ink = '#9baec0' if dim else color
            if reverse and part:
                draw.rectangle((x, y, x + 9 * len(part) - 1, y + 17), fill=ink)
                ink = BG
            for char in part:
                draw.text((x, y), char, font=FONTS[bold], fill=ink)
                x += 9
        if x > image.width - 16:
            raise ValueError(f'{name}: line wider than 120 columns')
    image.save(OUTPUT / (name + '.png'), optimize=True)


def capture(tmp):
    binary = tmp / 'ncdu-zfs'
    subprocess.run(['go', 'build', '-o', binary, './cmd/ncdu-zfs'], check=True)
    app = [binary, '--replay', 'testdata/lab-zfs-2.2.2/report']
    env = dict(os.environ, XDG_CONFIG_HOME=str(tmp / 'config'), XDG_CACHE_HOME=str(tmp / 'cache'),
               CLICOLOR_FORCE='1', TZ='UTC', LC_ALL='C.UTF-8')
    for key in ('TMUX', 'NO_COLOR', 'COLORTERM'):
        env.pop(key, None)

    def tmux(*args):
        return subprocess.check_output(['tmux', '-S', tmp / 'socket', '-f', '/dev/null',
                                        *args], env=env, text=True)

    def screen(name, marker, *keys):
        if keys:
            tmux('send-keys', *keys)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            frame = tmux('capture-pane', '-pe')
            if 'unsafe config' in frame:
                raise RuntimeError('unexpected configuration warning')
            if marker in frame:
                render(name, frame)
                return
            time.sleep(0.05)
        raise RuntimeError(f'{name}: did not see {marker}')

    OUTPUT.mkdir(exist_ok=True)
    render('report', subprocess.check_output([*app, 'report', 'tank/snaptest2'], env=env, text=True))
    tmux('new-session', '-d', '-x', '120', '-y', '30', *app, 'tank')
    try:
        screen('browser', '11 children')
        screen('properties', 'usedbysnapshots', 'j', 'j', 'j', 'i')
        screen('snapshots', '399.96 MiB', 'q', 't', 'r')
        screen('treemap', 'Area: USED', 'q', 'F2', *(['Down'] * 6), 'Space', 'Enter')
    finally:
        tmux('kill-server')


if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as directory:
        capture(Path(directory))

"""Run python3 docs/screenshots.py from the repo root on Linux.

Rendered with Go 1.26.12, tmux 3.4, Python 3.12.3, Pillow 10.2.0 and
DejaVu Sans Mono. Only the bundled synthetic replay is used.
"""

import contextlib
from functools import partial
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

    @contextlib.contextmanager
    def session(name, rows, *args):
        """Run the app in a fresh tmux server; reusing a socket races kill-server."""
        def tmux(*command):
            return subprocess.check_output(['tmux', '-S', tmp / name, '-f', '/dev/null',
                                            *command], env=env, text=True)

        tmux('new-session', '-d', '-x', '120', '-y', str(rows), *app, *args)
        try:
            yield partial(capture_screen, tmux)
        finally:
            tmux('kill-server')

    def capture_screen(tmux, name, marker, *keys, trim=False):
        """Send keys, wait for marker, then render the frame unless name is None.

        trim drops the blank rows around a centered dialog."""
        if keys:
            tmux('send-keys', *keys)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            frame = tmux('capture-pane', '-pe')
            if 'unsafe config' in frame:
                raise RuntimeError('unexpected configuration warning')
            if marker in frame:
                if name:
                    render(name, frame.strip('\n') + '\n' if trim else frame)
                return
            time.sleep(0.05)
        raise RuntimeError(f'{name or "wait"}: did not see {marker}')

    OUTPUT.mkdir(exist_ok=True)
    render('report', subprocess.check_output([*app, 'report', 'tank/snaptest2'], env=env, text=True))
    with session('pools', 12) as screen:
        screen('pools', 'Top-level vdevs')
    with session('browser', 30, 'tank') as screen:
        screen('browser', '11 children')
    with session('properties', 30, 'tank') as screen:
        screen(None, '11 children')
        screen('properties', 'usedbysnapshots', 'j', 'j', 'j', 'i')
    for name in ('snapshots', 'command'):
        with session(name, 30, 'tank') as screen:
            screen(None, '11 children')
            screen(name if name == 'snapshots' else None, '399.96 MiB', 'j', 'j', 'j', 't', 'r')
            if name == 'command':
                screen(None, 'Reclaim target', 'T')
                screen(None, 'frees 200.06 MiB', '200MiB', 'Enter')
                screen(name, 'never runs this', 'c', trim=True)
    with session('setup', 30, 'tank') as screen:
        screen(None, '11 children')
        screen('setup', 'Settings never authorize', 'F2')
    with session('treemap', 30, 'tank') as screen:
        screen(None, '11 children')
        screen('treemap', 'Area: USED', 'j', 'j', 'j', 'F2', *(['Down'] * 6), 'Space', 'Enter')
    for name, marker, key in (('waterfall', 'Pool accounting', 'W'), ('topology', 'Kernel inventory', 'V')):
        with session(name, 30, 'tank') as screen:
            screen(None, '11 children')
            screen(name, marker, 'j', 'j', 'j', 'F2', 'Space', 'Enter', key)


if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as directory:
        capture(Path(directory))

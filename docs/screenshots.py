"""Run python3 docs/screenshots.py from the repo root on Linux.

Rendered with Go 1.26.12, tmux 3.4, Python 3.12.3, Pillow 10.2.0 and
DejaVu Sans Mono. All frames use bundled synthetic replays. Demos pause
specific reads in temporary copies and use fixed holds in milliseconds.
We omit the spinner, capture age and replay scan timing, and sample
elapsed traversal time at one second.
Keep output filenames literal for the Go documentation checks.
"""

import contextlib
from functools import partial
import os
from pathlib import Path
import re
import shutil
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


def draw_screen(name, text):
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
    return image


def render(name, text):
    draw_screen(name, text).save(OUTPUT / name, optimize=True)


def demo(name, steps):
    frames, delays = [], []
    for key, caption, delay, text in steps:
        image = draw_screen(name, text)
        frame = Image.new('RGB', (image.width, image.height + 38), '#203447')
        frame.paste(image, (0, 38))
        draw = ImageDraw.Draw(frame)
        draw.rounded_rectangle((16, 6, 152, 31), radius=4, fill=COLORS[36])
        draw.text((84, 18), key, font=FONTS[1], anchor='mm', fill=BG)
        draw.text((170, 18), caption, font=FONTS[1], anchor='lm', fill=FG)
        frames.append(frame.quantize(colors=64, dither=Image.Dither.NONE))
        delays.append(delay)
    frames[0].save(OUTPUT / name, save_all=True, append_images=frames[1:],
                   duration=delays, loop=0, optimize=True)


def pause_read(path):
    """Block one replay read until the TUI shows the desired progress count."""
    data = path.read_bytes()
    path.unlink()
    os.mkfifo(path)
    pipe = os.fdopen(os.open(path, os.O_RDWR | os.O_NONBLOCK), 'wb', buffering=0)

    def resume():
        with pipe:
            if pipe.write(data) != len(data):
                raise RuntimeError(f'short write: {path}')
    return resume


def capture(tmp):
    binary = tmp / 'ncdu-zfs'
    subprocess.run(['go', 'build', '-o', binary, './cmd/ncdu-zfs'], check=True)
    lab = Path('testdata/lab-zfs-2.2.2/report')
    app = [binary, '--replay', lab]
    env = dict(os.environ, XDG_CONFIG_HOME=str(tmp / 'config'), XDG_CACHE_HOME=str(tmp / 'cache'),
               CLICOLOR_FORCE='1', TZ='UTC', LC_ALL='C.UTF-8')
    for key in ('TMUX', 'NO_COLOR', 'COLORTERM'):
        env.pop(key, None)

    @contextlib.contextmanager
    def session(name, rows, *args, replay=lab):
        """Run the app in a fresh tmux server; reusing a socket races kill-server."""
        def tmux(*command):
            return subprocess.check_output(['tmux', '-S', tmp / name, '-f', '/dev/null',
                                            *command], env=env, text=True)

        tmux('new-session', '-d', '-x', '120', '-y', str(rows), binary, '--replay', replay, *args)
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
                frame = re.sub(r'capture age \S+ · |[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏] ', '', frame)
                frame = re.sub(r'Scanned \d\d:\d\d:\d\d UTC · \S+ · ', '', frame)
                if name:
                    render(name, frame.strip('\n') + '\n' if trim else frame)
                return frame
            time.sleep(0.05)
        raise RuntimeError(f'{name or "wait"}: did not see {marker}')

    OUTPUT.mkdir(exist_ok=True)
    render('report.png', subprocess.check_output([*app, 'report', 'tank/snaptest2'], env=env, text=True))
    with session('pools', 12) as screen:
        screen('pools.png', 'Top-level vdevs')
    with session('browser', 30, 'tank') as screen:
        screen('browser.png', '11 children')
    with session('properties', 30, 'tank') as screen:
        screen(None, '11 children')
        screen('properties.png', 'usedbysnapshots', 'j', 'j', 'j', 'i')
    with session('snapshots', 30, 'tank') as screen:
        screen(None, '11 children')
        screen('snapshots.png', '399.96 MiB', 'j', 'j', 'j', 't', 'r')
        screen(None, 'Reclaim target', 'T')
        screen(None, 'frees 200.06 MiB', '200MiB', 'Enter')
        screen('command.png', 'never runs this', 'c', trim=True)
    with session('setup', 30, 'tank') as screen:
        screen(None, '11 children')
        screen('setup.png', 'Settings never authorize', 'F2')
    with session('treemap', 30, 'tank') as screen:
        screen(None, '11 children')
        screen('treemap.png', 'Area: USED', 'j', 'j', 'j', 'F2', *(['Down'] * 6), 'Space', 'Enter')
    for name, marker, key in (('waterfall.png', 'Pool accounting', 'W'), ('topology.png', 'Kernel inventory', 'V')):
        with session(name, 30, 'tank') as screen:
            screen(None, '11 children')
            screen(name, marker, 'j', 'j', 'j', 'F2', 'Space', 'Enter', key)

    with session('timeline', 14, 'tank') as screen:
        screen(None, '11 children')
        screen(None, '399.96 MiB', 'j', 'j', 'j', 't', 'r')
        screen(None, '11 children', 'Escape')
        screen('timeline.png', 'cached adjacent reclaim', 'F2', 'Space', 'Enter', 'T')
    with session('ancestry', 14, 'tank') as screen:
        screen(None, '11 children')
        screen('ancestry.png', 'Clones by snapshot', 'j', 'j', 'o')
    with session('arc', 16, 'tank') as screen:
        screen(None, '11 children')
        screen('arc.png', 'Demand hit rates', 'A')
    with session('meters', 10, 'tank') as screen:
        screen(None, '11 children')
        screen('meters.png', 'Replay frozen', 'F2', 'Space', *(['Down'] * 5), 'Space', 'Enter', 'L')

    studio = Path('testdata/studio')
    with session('pool-properties', 23, replay=studio) as screen:
        screen(None, 'Top-level vdevs')
        screen('pool-properties.png', 'lz4', 'i')
    with session('files', 13, replay=studio) as screen:
        screen(None, 'Top-level vdevs')
        screen(None, 'Enter to scan', 'f')
        screen('files.png', 'scratch.img', 'Enter')
    for name, rows, marker, key in (('meter-txgs.png', 21, 'Dirty at sync', '2'),
                                    ('meter-io.png', 13, 'Pool write B/s', '4')):
        with session(name, rows, replay=studio) as screen:
            screen(None, 'Top-level vdevs')
            screen(name, marker, 'F2', 'Space', *(['Down'] * 5), 'Space', 'Enter', 'L', key)

    with session('inspector', 24, 'tank') as screen:
        screen(None, '11 children')
        screen(None, '5 snapshots', 'j', 'j', 'j', 'F2', 'Space', 'Enter', 't')
        screen('inspector.png', 'not snapshot settings', 'i')
    with session('evidence', 22, 'tank') as screen:
        screen(None, '11 children')
        screen('evidence.png', 'Kernel features', 'F2', 'Space', 'Enter', 'E')

    # Show the completed traversal and the separate re-run preview together.
    special = Path('testdata/special')
    with session('special', 33, 'tank', replay=special) as screen:
        screen(None, '2 children')
        screen(None, 'Press Enter twice', 'M')
        result = screen(None, 'Top metadata types by blocks', 'Enter', 'Enter')
        plan = screen(None, 'Previous traversal', 'r')
        render('metadata.png', result + '\n' + re.sub(r'\n{3,}', '\n\n', plan))
        screen(None, 'Usable at 75%', 'Escape')
        screen(None, 'live coverage', 'p')
        full = screen(None, 'projects', 'a')
        render('placement.png', re.sub(r'\n{3,}', '\n\n', full))

    snaps = shutil.copytree(lab, tmp / 'snaps')
    second = pause_read(snaps / '0010.stdout')
    fourth = pause_read(snaps / '0012.stdout')
    with session('reclaim', 18, 'tank', replay=snaps) as screen:
        screen(None, '11 children')
        selected = screen(None, 'Used 650.17 MiB', 'j', 'j', 'j')
        snapshots = screen(None, '5 snapshots', 't')
        one = screen(None, 'Dry runs 1/4', 'r')
        second()
        three = screen(None, 'Dry runs 3/4')
        fourth()
        measured = screen(None, '399.96 MiB')
        target = screen(None, '200MiB', 'T', '200MiB')
        minimum = screen(None, 'frees 200.06 MiB', 'Enter')
        preview = screen(None, 'never runs this', 'c')
        demo('reclaim.gif', [
            ('↓ ↓ ↓', 'Select snaptest2', 1800, selected),
            ('t', 'Open snapshots. Reclaim is still unknown.', 2200, snapshots),
            ('r', 'Measure the oldest snapshot first', 1600, one),
            ('3 of 4', 'Add one snapshot per dry run', 1600, three),
            ('Result', 'Read RECLAIM down the column. A hold stops the dry runs at s5.', 2800, measured),
            ('T  200MiB', 'Set a reclaim target', 2200, target),
            ('Enter', 'The oldest two snapshots would free 200.06 MiB together', 2600, minimum),
            ('c', 'Preview only. No snapshots are deleted.', 4000, preview),
        ])

    blocks = shutil.copytree(special, tmp / 'blocks')
    resume = pause_read(blocks / 'metadata.blocks')
    with session('sizing', 22, 'tank', replay=blocks) as screen:
        screen(None, '2 children')
        preview = screen(None, 'Press Enter twice', 'M')
        confirm = screen(None, 'Confirm heavy I/O', 'Enter')
        running = screen(None, 'Running zdb · elapsed 1.0s', 'Enter')
        resume()
        result = screen(None, 'Usable at 75%')
        archive = screen(None, 'live coverage', 'p')
        detail = screen('placement-detail.png', 'file_indirect 300/512', 'Enter')
        screen(None, 'live coverage', 'Escape')
        projects = screen(None, 'projects', 'a')
        demo('special.gif', [
            ('M', 'Preview the pool traversal and check the special allocation', 2800, preview),
            ('Enter', 'Check the heavy I/O warning before confirming', 2100, confirm),
            ('Enter', 'Follow the traversal. Esc cancels it.', 1800, running),
            ('Result', 'Compare metadata alone with different small-block limits', 3000, result),
            ('p', 'Cached placement: archive still has metadata on normal vdevs', 3000, archive),
            ('Enter', 'Open archive. Most normal bytes are file indirect blocks.', 3200, detail),
            ('Esc then a', 'Back to the table. Show all datasets, including projects entirely on special.', 4000, projects),
        ])


if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as directory:
        capture(Path(directory))

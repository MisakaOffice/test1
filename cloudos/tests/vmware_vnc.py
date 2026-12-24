"""Minimal loopback-only RFB client for disposable VMware QA guests: screenshot, click, keys."""

import argparse
import socket
import struct
import time
import zlib
from pathlib import Path


KEYS = {'enter': 0xff0d, 'tab': 0xff09, 'esc': 0xff1b, 'space': 0x20, 'backspace': 0xff08,
        'up': 0xff52, 'down': 0xff54, 'left': 0xff51, 'right': 0xff53, 'home': 0xff50,
        'end': 0xff57, 'pageup': 0xff55, 'pagedown': 0xff56, 'f2': 0xffbf, 'f4': 0xffc1, 'f12': 0xffc9,
        'ctrl': 0xffe3, 'alt': 0xffe9, 'shift': 0xffe1, 'delete': 0xffff}
SHIFTED = set('~!@#$%^&*()_+{}|:"<>?')
UNSHIFTED = {
    '~': '`', '!': '1', '@': '2', '#': '3', '$': '4', '%': '5',
    '^': '6', '&': '7', '*': '8', '(': '9', ')': '0', '_': '-',
    '+': '=', '{': '[', '}': ']', '|': '\\', ':': ';', '"': "'",
    '<': ',', '>': '.', '?': '/',
}


def png_bytes(width, height, rgb):
    def chunk(kind, data):
        return struct.pack('>I', len(data)) + kind + data + struct.pack('>I', zlib.crc32(kind + data))
    stride = width * 3
    raw = b''.join(b'\0' + rgb[row * stride:(row + 1) * stride] for row in range(height))
    return (b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', struct.pack('>IIBBBBB', width, height, 8, 2, 0, 0, 0))
            + chunk(b'IDAT', zlib.compress(raw, 6)) + chunk(b'IEND', b''))


class Session:
    def __init__(self, port, timeout=10):
        self.sock = socket.create_connection(('127.0.0.1', port), timeout=timeout)
        version = self.read(12)
        if not version.startswith(b'RFB '):
            raise RuntimeError(f'not an RFB server: {version!r}')
        self.sock.sendall(b'RFB 003.008\n')
        count = self.read(1)[0]
        if count == 0:
            raise RuntimeError(self.read(struct.unpack('>I', self.read(4))[0]).decode(errors='replace'))
        if 1 not in self.read(count):
            raise RuntimeError('server requires VNC authentication; QA guests must use loopback without a password')
        self.sock.sendall(b'\x01')
        if struct.unpack('>I', self.read(4))[0] != 0:
            raise RuntimeError('RFB security handshake failed')
        self.sock.sendall(b'\x01')
        self.width, self.height = struct.unpack('>HH', self.read(4))
        self.read(16)
        self.read(struct.unpack('>I', self.read(4))[0])
        self.sock.sendall(struct.pack('>BxxxBBBBHHHBBBxxx', 0, 32, 24, 0, 1, 255, 255, 255, 16, 8, 0))
        self.sock.sendall(struct.pack('>BxHi', 2, 1, 0))
        self.frame = bytearray(self.width * self.height * 4)

    def read(self, size):
        data = bytearray()
        while len(data) < size:
            part = self.sock.recv(size - len(data))
            if not part:
                raise ConnectionError('RFB connection closed')
            data += part
        return bytes(data)

    def refresh(self):
        self.sock.sendall(struct.pack('>BBHHHH', 3, 0, 0, 0, self.width, self.height))
        while True:
            kind = self.read(1)[0]
            if kind == 0:
                self.read(1)
                for _ in range(struct.unpack('>H', self.read(2))[0]):
                    x, y, w, h, encoding = struct.unpack('>HHHHi', self.read(12))
                    if encoding != 0:
                        raise RuntimeError(f'unexpected RFB encoding {encoding}')
                    pixels = self.read(w * h * 4)
                    for row in range(h):
                        start = ((y + row) * self.width + x) * 4
                        self.frame[start:start + w * 4] = pixels[row * w * 4:(row + 1) * w * 4]
                return
            if kind == 1:
                self.read(3)
                self.read(struct.unpack('>H', self.read(2))[0] * 6)
            elif kind == 3:
                self.read(3)
                self.read(struct.unpack('>I', self.read(4))[0])
            elif kind != 2:
                raise RuntimeError(f'unexpected RFB message {kind}')

    def screenshot(self, path):
        self.refresh()
        rgb = bytearray(self.width * self.height * 3)
        rgb[0::3], rgb[1::3], rgb[2::3] = self.frame[0::4], self.frame[1::4], self.frame[2::4]
        Path(path).write_bytes(png_bytes(self.width, self.height, bytes(rgb)))
        return self.width, self.height

    def pointer(self, x, y, buttons):
        self.sock.sendall(struct.pack('>BBHH', 5, buttons, x, y))

    def click(self, x, y):
        self.pointer(x, y, 0)
        time.sleep(0.05)
        self.pointer(x, y, 1)
        time.sleep(0.08)
        self.pointer(x, y, 0)

    def scroll(self, x, y, steps):
        mask = 8 if steps < 0 else 16
        for _ in range(abs(steps)):
            self.pointer(x, y, mask)
            self.pointer(x, y, 0)
            time.sleep(0.03)

    def key(self, keysym, down):
        self.sock.sendall(struct.pack('>BBxxI', 4, int(down), keysym))

    def press(self, combo):
        syms = [KEYS[name] if name in KEYS else ord(name) for name in combo.lower().split('+')]
        for sym in syms:
            self.key(sym, True)
            time.sleep(0.03)
        for sym in reversed(syms):
            self.key(sym, False)
            time.sleep(0.03)

    def type(self, text):
        for character in text:
            shifted = character.isupper() or character in SHIFTED
            key = character.lower() if character.isalpha() else UNSHIFTED.get(character, character)
            if shifted:
                self.key(KEYS['shift'], True)
            self.key(ord(key), True)
            self.key(ord(key), False)
            if shifted:
                self.key(KEYS['shift'], False)
            time.sleep(0.02)

    def close(self):
        self.sock.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('port', type=int)
    sub = parser.add_subparsers(dest='action', required=True)
    shot = sub.add_parser('shot')
    shot.add_argument('path', type=Path)
    click = sub.add_parser('click')
    click.add_argument('x', type=int)
    click.add_argument('y', type=int)
    click.add_argument('--then-shot', type=Path)
    click.add_argument('--wait', type=float, default=1.5)
    watch = sub.add_parser('click-watch', help='click, then capture frames with host monotonic offsets')
    watch.add_argument('x', type=int)
    watch.add_argument('y', type=int)
    watch.add_argument('folder', type=Path)
    watch.add_argument('--seconds', type=float, default=60)
    watch.add_argument('--interval', type=float, default=0.5)
    scroll = sub.add_parser('scroll')
    scroll.add_argument('x', type=int)
    scroll.add_argument('y', type=int)
    scroll.add_argument('steps', type=int)
    key = sub.add_parser('key')
    key.add_argument('combo')
    text = sub.add_parser('type')
    text.add_argument('text')
    args = parser.parse_args()
    if not 5900 <= args.port <= 5999:
        parser.error('QA VNC ports are restricted to 5900-5999')
    session = Session(args.port)
    try:
        if args.action == 'shot':
            print(session.screenshot(args.path))
        elif args.action == 'click':
            session.click(args.x, args.y)
            if args.then_shot:
                time.sleep(args.wait)
                print(session.screenshot(args.then_shot))
        elif args.action == 'click-watch':
            watch_after_click(args, session)
        elif args.action == 'scroll':
            session.scroll(args.x, args.y, args.steps)
        elif args.action == 'key':
            session.press(args.combo)
        else:
            session.type(args.text)
    finally:
        session.close()


def watch_after_click(args, session):
    args.folder.mkdir(parents=True, exist_ok=False)
    log = (args.folder / 'frames.tsv').open('w', encoding='utf-8')
    print('offset_s\twall\tframe\tdistinct_colors_sampled', file=log, flush=True)
    session.click(args.x, args.y)
    started = time.monotonic()
    print(f'clicked\t{time.strftime("%H:%M:%S")}', flush=True)
    index, previous = 0, None
    while time.monotonic() - started < args.seconds:
        try:
            session.refresh()
        except (OSError, ConnectionError):
            session.close()
            time.sleep(args.interval)
            try:
                session.__init__(args.port)
            except OSError:
                pass
            continue
        frame = bytes(session.frame)
        if frame != previous:
            offset = time.monotonic() - started
            name = f'f{index:04d}-{offset:07.2f}.png'
            rgb = bytearray(session.width * session.height * 3)
            rgb[0::3], rgb[1::3], rgb[2::3] = frame[0::4], frame[1::4], frame[2::4]
            (args.folder / name).write_bytes(png_bytes(session.width, session.height, bytes(rgb)))
            sampled = len({frame[i:i + 3] for i in range(0, len(frame), 4 * 997)})
            print(f'{offset:.2f}\t{time.strftime("%H:%M:%S")}\t{name}\t{sampled}', file=log, flush=True)
            previous, index = frame, index + 1
        time.sleep(args.interval)
    log.close()


if __name__ == '__main__':
    main()

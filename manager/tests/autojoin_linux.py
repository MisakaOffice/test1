"""Run with unshare -nm --propagation private python3 -B autojoin_linux.py beside both Linux binaries."""

import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
from urllib.request import Request, urlopen


BIN = Path(__file__).resolve().parent


def run(*args):
    subprocess.run(args, check=True, timeout=4)


def stop(process):
    if process.poll() is None:
        process.terminate()
        process.wait(5)


def exercise(directory):
    config = directory / 'agent.json'
    config.write_text(json.dumps({'auto_join': True, 'name': 'guest-qa', 'allow_power': False}))
    config.chmod(0o600)
    manager = [BIN / 'cluster-server', '-dir', directory]
    run(*manager, '-init')
    admin = json.loads((directory / 'cluster.json').read_text())['admin_token']

    def request(path, body=None):
        data = json.dumps(body).encode() if body is not None else None
        req = Request('http://127.0.0.1:9843/api/manage/' + path, data,
                      {'Authorization': 'Bearer ' + admin, 'Content-Type': 'application/json'})
        with urlopen(req, timeout=2) as response:
            return json.load(response)

    def wait_for(check, label):
        deadline = time.monotonic() + 13
        while time.monotonic() < deadline:
            try:
                state = request('snapshot')
                if check(state):
                    print('PASS', label, flush=True)
                    return state
            except ConnectionError:
                pass
            time.sleep(.25)
        raise TimeoutError(label)

    namespace = subprocess.Popen(['unshare', '-n', 'sleep', '70'])
    processes = [namespace]
    try:
        peer = ['nsenter', '-t', str(namespace.pid), '-n']
        for _ in range(100):
            if not os.path.samefile(f'/proc/{namespace.pid}/ns/net', '/proc/self/ns/net'):
                break
            time.sleep(.01)
        else:
            raise RuntimeError('missing isolated peer')
        run('ip', 'link', 'add', 'manager0', 'type', 'veth', 'peer', 'name', 'terminal0')
        run('ip', 'link', 'set', 'terminal0', 'netns', str(namespace.pid))
        for prefix, nic, ip in [([], 'manager0', '10.82.0.1/24'), (peer, 'terminal0', '10.82.0.2/24')]:
            run(*prefix, 'ip', 'link', 'set', 'lo', 'up')
            run(*prefix, 'ip', 'addr', 'add', ip, 'dev', nic)
            run(*prefix, 'ip', 'link', 'set', nic, 'up')
        run(*peer, 'ip', 'route', 'add', '224.0.0.0/4', 'dev', 'terminal0')
        server = subprocess.Popen(manager)
        processes.append(server)
        time.sleep(.4)
        agent_args = [*peer, BIN / 'guestool-linux']
        env = dict(os.environ, CONFIG_PATH=str(config))
        agent = subprocess.Popen(agent_args, env=env)
        processes.append(agent)
        state = wait_for(lambda data: len(data.get('pending', [])) == 1, 'discovery without manual address')
        assert not state['terminals'] and state['pending'][0]['ip'] == '10.82.0.2'
        request('join/approve', [state['pending'][0]['id']])
        state = wait_for(lambda data: data['terminals'] and data['terminals'][0]['online'], 'approval and heartbeat')
        bound = json.loads(config.read_text())
        assert bound['server_pin'] and bound['terminal_token'] and not bound.get('join_secret')
        stop(agent)
        stop(server)
        run('ip', 'addr', 'del', '10.82.0.1/24', 'dev', 'manager0')
        run('ip', 'addr', 'add', '10.82.0.3/24', 'dev', 'manager0')
        processes.append(subprocess.Popen(manager))
        time.sleep(.4)
        processes.append(subprocess.Popen(agent_args, env=env))
        previous = state['terminals'][0]['last_seen']
        state = wait_for(lambda data: data['terminals'][0]['last_seen'] != previous,
                         'agent and manager restart with changed manager IP')
        restored = json.loads(config.read_text())
        assert len(state['terminals']) == 1 and not state.get('pending')
        assert restored['server_url'] == 'https://10.82.0.3:9845'
        for key in ('server_pin', 'terminal_id', 'terminal_token'):
            assert bound[key] == restored[key]
        print('PASS original binding retained', flush=True)
    finally:
        for process in reversed(processes):
            stop(process)


if __name__ == '__main__':
    if os.geteuid() or any(os.path.samefile(f'/proc/self/ns/{kind}', f'/proc/1/ns/{kind}') for kind in ('mnt', 'net')):
        raise RuntimeError('requires a private mount and network namespace')
    if os.listdir('/sys/class/net') != ['lo']:
        import socket
        if socket.if_nameindex() != [(1, 'lo')]:
            raise RuntimeError('requires empty network namespace')
    run('mount', '-t', 'tmpfs', '-o', 'mode=0755', 'tmpfs', '/run')
    with tempfile.TemporaryDirectory() as root:
        exercise(Path(root))

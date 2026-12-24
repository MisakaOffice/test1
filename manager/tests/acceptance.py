"""Exercise locally built binaries on an isolated test host without installing services."""

import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import time
from urllib.request import Request, urlopen


BIN = Path(os.getenv('FLEET_TEST_BIN', Path(__file__).resolve().parent)).resolve()
WINDOWS = os.name == 'nt'


def binary(name):
    return BIN / (name + '.exe' if WINDOWS else name)


def wait_for(read, predicate, description):
    deadline = time.monotonic() + 14
    while time.monotonic() < deadline:
        result = read()
        if predicate(result):
            print("PASS", description, flush=True)
            return result
        time.sleep(0.35)
    raise TimeoutError(description)


def stop(process):
    if process.poll() is None:
        process.terminate()
        process.wait(6)


def protect_fixture(path):
    if WINDOWS:
        flags = '(OI)(CI)F' if path.is_dir() else 'F'
        for args in (['/setowner', '*S-1-5-32-544'],
                     ['/inheritance:r', '/grant:r', '*S-1-5-32-544:' + flags, '*S-1-5-18:' + flags]):
            subprocess.run(['icacls', str(path), *args], check=True, timeout=5, stdout=subprocess.DEVNULL)
    else:
        path.chmod(0o700 if path.is_dir() else 0o600)


def exercise(root):
    if not WINDOWS and (os.geteuid() != 0 or Path('/run/guestool').exists()):
        raise RuntimeError('Use a fresh private mount namespace with an empty /run')
    if WINDOWS and Path(r'\\.\pipe\Guestool.Agent').exists():
        raise RuntimeError('A Guestool service is already running')
    with socket.socket() as probe:
        probe.bind(('127.0.0.1', 0))
        port = probe.getsockname()[1]
    server_args = [binary('cluster-server'), '-dir', root]
    subprocess.run([*server_args, '-init'], check=True, timeout=5)
    config = root / 'cluster.json'
    secrets = json.loads(config.read_text())
    secrets['listen'] = f'127.0.0.1:{port}'
    config.write_text(json.dumps(secrets))
    url = 'http://' + secrets['listen']
    token = secrets['admin_token']
    agent_config = root / 'agent.json'
    agent_config.write_text(json.dumps(dict(server_url=url, allow_power=False)))

    def admin(*args):
        return subprocess.check_output([binary('clusterctl'), *args], timeout=5,
                                       env=dict(os.environ, CLUSTER_URL=url, CLUSTER_TOKEN=token))

    def status():
        return json.loads(admin('status'))

    def local(*args):
        return json.loads(subprocess.check_output([binary('guestoolctl'), *args], timeout=5))

    def guest():
        return subprocess.Popen([binary('guestool-windows' if WINDOWS else 'guestool-linux')], env=dict(os.environ, CONFIG_PATH=str(agent_config)))

    server = subprocess.Popen(server_args)
    try:
        time.sleep(0.3)
        agent = guest()
        try:
            time.sleep(0.6)
            assert not local('status')['terminal']['online'] and not status()['terminals']
            settings = dict(server_url=url, name='local-acceptance',
                            enrollment_token=secrets['enrollment_token'], allow_power=False)
            command = [binary('guestoolctl'), 'configure']
            response = subprocess.check_output(command, input=json.dumps(settings).encode(), timeout=6)
            assert json.loads(response)['ok']
            print('PASS unbound startup and local configuration', flush=True)
            state = wait_for(status, lambda data: data['terminals'] and data['terminals'][0]['online'], 'enrollment and heartbeat')
            device = state['terminals'][0]
            assert device['inventory']['os'] == ('windows' if WINDOWS else 'linux') and device['inventory']['memory_bytes'] > 0
            assert device['metrics']['uptime_seconds'] > 0 and device['inventory']['cpu']
            identity = json.loads(agent_config.read_text())
            assert identity['terminal_token'] and not identity.get('enrollment_token')
            target = str(device['id'])
            admin('group', '-ids', target, '-value', 'lab')
            admin('notify', '-ids', target, '-message', 'local-test')
            admin('assist', '-ids', target, '-message', 'consent-test')
            def waiting(data):
                return data['terminal']['group'] == 'lab' and len(data['tasks'] or []) == 2
            view = wait_for(lambda: local('status'), waiting, 'group, notification and assistance via local IPC')
            assert identity['terminal_token'] not in json.dumps(view)
            request = next(item for item in view['tasks'] if item['type'] == 'assist')
            assert request['status'] == 'running'
            assert local('reject', str(request['id']))['ok']
            wait_for(status, lambda data: {job['status'] for job in data['tasks']} == {'success', 'rejected'}, 'notification receipt and explicit rejection')
            stop(agent)
            stop(server)
            server = subprocess.Popen(server_args)
            time.sleep(0.3)
            admin('notify', '-ids', target, '-message', 'after-restart')
            agent = guest()
            restarted = wait_for(status, lambda data: data['tasks'][0]['status'] == 'success', 'recovery and delivery after both restarts')
            assert len(restarted['terminals']) == 1 and restarted['terminals'][0]['id'] == device['id']
            assert len(restarted['audit']) >= 7 and len(restarted['tasks']) == 3
            assert json.loads(agent_config.read_text())['terminal_token'] == identity['terminal_token']
            print('PASS credential reuse, task and audit persistence', flush=True)
            stop(agent)
            def post(path, data, credential=None):
                request = Request(url + '/api/agent/' + path, data=json.dumps(data).encode(),
                                  headers={'Content-Type': 'application/json'})
                if credential:
                    request.add_header('Authorization', 'Bearer ' + credential)
                with urlopen(request, timeout=5) as response:
                    return json.load(response)

            os_name = 'windows' if WINDOWS else 'linux'
            cloud_code = json.loads(admin('pair', '-ids', target, '-instance', 'cloudos', '-os', 'cloudos', '-confirm'))
            cloud = post('register', dict(enrollment_token=cloud_code['code'], agent_mode='cloudos',
                                           current_system='cloudos', instance_id='cloudos', mac=identity['mac'], name='lab'))
            system = dict(id='test-instance', name='Test', alias='lab', os=os_name, mode='restore', revision='V1 r2')
            post('heartbeat', dict(status='online_cloudos', current_system='cloudos', instance_id='cloudos',
                                   boot_id='isolated-test', capabilities=['boot_system'], systems=[system]), cloud['terminal_token'])
            pair = json.loads(admin('pair', '-ids', target, '-instance', system['id'], '-os', os_name, '-confirm'))
            admin('revoke', '-ids', target, '-instance', 'legacy', '-os', 'guest', '-confirm')
            agent_config.write_text(json.dumps(dict(server_url=url, mac=identity['mac'], instance_id=system['id'],
                                                     enrollment_token=pair['code'], allow_power=False)))
            agent = guest()
            bound = wait_for(status, lambda data: data['terminals'][0]['instance_id'] == system['id'],
                             'real Guestool pairs to simulated CloudOS inventory')
            assert len(bound['terminals']) == 1 and len(bound['terminals'][0]['bindings']) == 2
            assert bound['terminals'][0]['group'] == 'lab' and 'enter_cloudos' not in bound['terminals'][0]['capabilities']
            assert pair['code'] not in json.dumps(bound) and not json.loads(agent_config.read_text()).get('enrollment_token')
            admin('notify', '-ids', target, '-message', 'paired-test')
            wait_for(status, lambda data: data['tasks'][0]['status'] == 'success', 'paired notification and receipt')
            stop(agent)
            system['id'] = 'handoff-test'
            post('heartbeat', dict(status='online_cloudos', current_system='cloudos', instance_id='cloudos',
                                   boot_id='isolated-next', capabilities=['boot_system'], systems=[system]), cloud['terminal_token'])
            code = json.loads(admin('pair', '-ids', target, '-instance', system['id'], '-os', os_name, '-confirm'))
            destination = post('register', dict(enrollment_token=code['code'], agent_mode='guest', current_system=os_name,
                                                instance_id=system['id'], mac=identity['mac'], name='destination'))
            admin('boot_system', '-ids', target, '-alias', 'lab', '-mode', 'restore', '-confirm')
            request = Request(url + '/api/agent/tasks?boot_id=isolated-next',
                              headers={'Authorization': 'Bearer ' + cloud['terminal_token']})
            with urlopen(request, timeout=5) as response:
                jobs = json.load(response)
            assert len(jobs) == 1 and json.loads(jobs[0]['payload_json'])['instance_id'] == system['id']
            assert status()['tasks'][0]['status'] == 'waiting_guest'
            agent_config.write_text(json.dumps(dict(server_url=url, mac=identity['mac'], device_mac=identity['mac'],
                                                     instance_id=system['id'], allow_power=False, **destination)))
            agent = guest()
            verified = wait_for(status, lambda data: data['tasks'][0]['status'] == 'verified',
                                'real Guestool handoff challenge after simulated CloudOS claim (no reboot)')
            assert verified['tasks'][0]['id'] == jobs[0]['id'] and verified['terminals'][0]['instance_id'] == system['id']
            stop(agent)
            source = dict(system, id='reference', revision='V1 r5', lineage_id='family',
                          v0_sha256='a'*64, content_sha256='b'*64, lan_eligible=True)
            receiver = dict(source, id='student', revision='V1 r2', content_sha256='c'*64)
            peer = post('register', dict(enrollment_token=secrets['enrollment_token'], agent_mode='cloudos',
                                         current_system='cloudos', instance_id='cloudos', mac='02:99:00:00:00:11', name='peer'))
            def report(binding, item):
                post('heartbeat', dict(status='online_cloudos', current_system='cloudos', instance_id='cloudos',
                                       boot_id='lan-session', capabilities=['lan_prepare'], systems=[item]), binding['terminal_token'])
            report(cloud, source)
            report(peer, receiver)
            args = ['-source', target, '-instance', source['id'], '-ids', str(peer['terminal_id'])]
            preview = json.loads(admin('lan-plan', *args))
            assert [row['state'] for row in preview['rows']] == ['ready', 'ready']
            prepare = ['lan-prepare', *args, '-digest', preview['digest'], '-confirm']
            batch = json.loads(admin(*prepare))['batch']
            assert batch
            try:
                admin(*prepare)
            except subprocess.CalledProcessError:
                pass
            else:
                raise AssertionError('replayed LAN plan')
            for binding, item, role in ((cloud, source, 'sender'), (peer, receiver, 'receiver')):
                request = Request(url + '/api/agent/tasks?boot_id=lan-session',
                                  headers={'Authorization': 'Bearer ' + binding['terminal_token']})
                with urlopen(request, timeout=5) as response:
                    jobs = json.load(response)
                assert len(jobs) == 1 and jobs[0]['type'] == 'lan_' + role
                payload = json.loads(jobs[0]['payload_json'])
                assert payload['instance_id'] == item['id'] and payload['content_sha256'] == item['content_sha256']
                post(f"tasks/{jobs[0]['id']}/progress", dict(status='success', progress=100), binding['terminal_token'])
            results = [job['status'] for job in status()['tasks'] if job.get('batch') == batch]
            assert results == ['success', 'success']
            print('PASS isolated LAN role preflight, replay rejection, scoped claims and receipts (simulated CloudOS)', flush=True)
            if not WINDOWS or os.environ.get('FLEET_TEST_WINDOWS_PRIVATE') == '1':
                persistent = root / 'persistent'
                persistent.mkdir(mode=0o700)
                protect_fixture(persistent)
                generic = json.dumps(dict(server_url=url, state_dir=str(persistent), instance_id=source['id'], allow_power=False))
                agent_config.unlink()
                agent_config.write_text(generic)
                protect_fixture(agent_config)
                code = json.loads(admin('pair', '-ids', target, '-instance', source['id'], '-os', os_name, '-confirm'))
                pair_file = persistent / 'pair.json'
                pair_file.write_text(json.dumps(dict(server_url=url, instance_id=source['id'], mac=identity['mac'], enrollment_token=code['code'])))
                protect_fixture(pair_file)
                agent = guest()
                def paired(data):
                    return any(device['id'] == int(target) and device['instance_id'] == source['id'] for device in data['terminals'])
                wait_for(status, paired, 'external state enrollment')
                stop(agent)
                saved = (persistent / 'identity.json').read_bytes()
                assert not pair_file.exists() and agent_config.read_text() == generic and json.loads(saved)['terminal_id'] == int(target)
                agent_config.unlink()
                agent_config.write_text(generic)
                protect_fixture(agent_config)
                admin('notify', '-ids', target, '-message', 'after-policy-restore')
                agent = guest()
                recovered = wait_for(status, lambda data: data['tasks'][0]['status'] == 'success', 'external identity reuse after restoring policy file')
                assert paired(recovered) and len(recovered['terminals']) == 2 and (persistent / 'identity.json').read_bytes() == saved
                assert json.loads(saved)['terminal_token'] not in json.dumps(recovered)
        finally:
            stop(agent)
    finally:
        stop(server)


if __name__ == '__main__':
    os.umask(0o077)
    with tempfile.TemporaryDirectory() as directory:
        exercise(Path(directory))

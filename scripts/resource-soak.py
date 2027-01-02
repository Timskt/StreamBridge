#!/usr/bin/env python3
"""Opt-in loopback resource soak for a prebuilt Standard StreamBridge."""
import argparse
import hashlib
from http.client import HTTPConnection, IncompleteRead
import io
import json
import os
from pathlib import Path
import platform
import secrets
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
from contextlib import ExitStack, closing
from email.message import Message

from PIL import Image


CHILD_ENV = {'PATH': os.environ.get('PATH', os.defpath), 'GOMAXPROCS': '2'}
WINDOWS = sys.platform == 'win32'
if WINDOWS:
    for name in ('SystemRoot', 'WINDIR', 'TEMP', 'TMP'):
        if name in os.environ:
            CHILD_ENV[name] = os.environ[name]
WINDOWS_GROUP = subprocess.CREATE_NEW_PROCESS_GROUP if WINDOWS else 0
MIB = 1 << 20


def until(check, seconds, label):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if result := check():
            return result
        time.sleep(0.1)
    raise RuntimeError(label)


def stop_process(process):
    if process.poll() is not None:
        return
    if not WINDOWS:
        return stop_process_with_signal(process, process.terminate)

    import psutil

    # Keep process identities so fallback cleanup can reach a child even if
    # the parent has exited. psutil checks identity before killing a PID.
    try:
        descendants = psutil.Process(process.pid).children(recursive=True)
    except psutil.NoSuchProcess:
        if process.poll() is not None:
            return
        raise
    try:
        stop_process_with_signal(process, lambda: process.send_signal(signal.CTRL_BREAK_EVENT))
    finally:
        _, survivors = psutil.wait_procs(descendants, timeout=2)
        for child in survivors:
            try:
                child.kill()
            except psutil.NoSuchProcess:
                continue
        if survivors:
            _, remaining = psutil.wait_procs(survivors, timeout=3)
            if remaining:
                raise RuntimeError('loopback descendants survived forced teardown')
            raise RuntimeError('loopback descendants required forced teardown')


def stop_process_with_signal(process, send):
    try:
        send()
        process.wait(timeout=8)
    except (OSError, subprocess.TimeoutExpired):
        if process.poll() is not None:
            return
        try:
            process.kill()
            process.wait(timeout=3)
        except (OSError, subprocess.TimeoutExpired):
            raise RuntimeError('loopback process survived forced teardown') from None
        raise RuntimeError('loopback process required forced teardown') from None


def start_process(stack, argv):
    process = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                               stderr=subprocess.DEVNULL, env=CHILD_ENV, creationflags=WINDOWS_GROUP)
    stack.callback(stop_process, process)
    return process


def process_stat(pid):
    path = Path('/proc') / str(pid)
    # comm can contain spaces. Remaining values begin at stat field 3.
    fields = (path / 'stat').read_text().rsplit(')', 1)[1].split()
    page_mib = os.sysconf('SC_PAGE_SIZE') / (1 << 20)
    return {'pid': pid, 'start_ticks': int(fields[19]), 'threads': int(fields[17]),
            'cpu_seconds': (int(fields[11]) + int(fields[12])) / os.sysconf('SC_CLK_TCK'),
            'rss_mib': int(fields[21]) * page_mib}


def ffmpeg_children(pid):
    child_ids = set()
    for children in (Path('/proc') / str(pid) / 'task').glob('*/children'):
        try:
            child_ids.update(map(int, children.read_text().split()))
        except FileNotFoundError:
            continue
    result = []
    for pid in sorted(child_ids):
        path = Path('/proc') / str(pid)
        try:
            if not (path / 'comm').read_text().strip().lower().startswith('ffmpeg'):
                continue
            stats = process_stat(pid)
            totals = dict(line.split(':', 1) for line in (path / 'smaps_rollup').read_text().splitlines() if ':' in line)
            stats['private_mib'] = sum(int(totals[k].split()[0]) for k in ('Private_Clean', 'Private_Dirty')) / 1024
            stats['anonymous_rss_mib'] = int(totals['Anonymous'].split()[0]) / 1024
            result.append(stats)
        except (FileNotFoundError, ProcessLookupError):
            continue
    return result


def portable_sampler(pid):
    import psutil

    parent = psutil.Process(pid)

    def sample(process):
        with process.oneshot():
            memory = process.memory_info()
            private_bytes = memory.private if WINDOWS else getattr(process.memory_full_info(), 'uss', None)
            cpu = process.cpu_times()
            result = {'pid': process.pid, 'start_ticks': process.create_time(), 'threads': process.num_threads(),
                      'cpu_seconds': cpu.user + cpu.system, 'rss_mib': memory.rss / MIB}
            if private_bytes is not None:
                result['private_mib'] = private_bytes / MIB
            if WINDOWS:
                result['handles'] = process.num_handles()
                result['peak_rss_mib'] = memory.peak_wset / MIB
                result['peak_private_mib'] = memory.peak_pagefile / MIB
            return result

    def processes():
        samples = []
        for child in parent.children():
            try:
                if child.name().lower().startswith('ffmpeg'):
                    samples.append(sample(child))
            except psutil.NoSuchProcess:
                continue
        return sample(parent), samples

    return processes


class Frames:
    def __init__(self, worker, name, mask_points=((6, 6),)):
        self.name = name
        self.mask_points = mask_points
        self.started = time.monotonic()
        self.count = self.changes = self.dark = self.green = self.red = 0
        self.first = self.last = self.last_change = self.max_gap = self.max_change_gap = 0.0
        self.previous = None
        self.error = None
        self.worker = worker
        self.lock = threading.Lock()
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self.run, daemon=True)

    def run(self):
        try:
            self.worker(self)
        except (OSError, EOFError, IncompleteRead) as error:
            if not self.stop.is_set():
                self.error = type(error).__name__
        except Exception as error:
            self.error = type(error).__name__

    def frame(self, image):
        with self.lock:
            now = time.monotonic()
            pixels = hashlib.blake2s(image.tobytes(), digest_size=16).digest()
            changed = pixels != self.previous
            if self.first == 0:
                self.first = now - self.started
            if self.last:
                self.max_gap = max(self.max_gap, now - self.last)
            if changed:
                if self.last_change:
                    self.max_change_gap = max(self.max_change_gap, now - self.last_change)
                self.last_change = now
                self.changes += 1
            self.last, self.previous = now, pixels
            self.count += 1
            # All sentinels are inside their boxes, mapped to the 80x45 image.
            self.dark += all(max(image.getpixel(point)) <= 28 for point in self.mask_points)
            r, g, b = image.getpixel((8, 26))
            self.green += g >= 120 and g - max(r, b) >= 50
            self.red += r >= 120 and r - max(g, b) >= 50

    def snapshot(self):
        with self.lock:
            now = time.monotonic()
            return {'frames': self.count, 'changes': self.changes, 'mask_dark': self.dark,
                    'green': self.green, 'red': self.red, 'first_ms': round(self.first * 1000),
                    'max_gap_ms': round(max(self.max_gap, now - self.last if self.last else 0) * 1000),
                    'max_change_gap_ms': round(max(self.max_change_gap, now - self.last_change if self.last_change else 0) * 1000)}

    def healthy(self):
        if self.error or not self.thread.is_alive():
            raise RuntimeError(f'{self.name} stream ended while subscribed ({self.error or "EOF"})')


def read_exact(stream, size):
    if len(data := stream.read(size)) != size:
        raise EOFError()
    return data


def read_rtsp(stack, rtsp, path, token):
    # Pixel decode runs in the test driver. Its process is excluded from the
    # gateway's direct-child FFmpeg resource totals.
    decoder = subprocess.Popen(['ffmpeg', '-nostdin', '-hide_banner', '-loglevel', 'error',
                                '-threads', '1', '-filter_threads', '1', '-rtsp_transport', 'tcp',
                                '-analyzeduration', '100000', '-probesize', '4096', '-i',
                                f'rtsp://reader:{token}@127.0.0.1:{rtsp}/{path}', '-an', '-vf', 'scale=80:45',
                                '-pix_fmt', 'rgb24', '-vsync', '0', '-threads', '1', '-f', 'rawvideo', 'pipe:1'],
                               stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                               env=CHILD_ENV, creationflags=WINDOWS_GROUP)
    stack.callback(stop_process, decoder)

    def worker(frames):
        # ExitStack signals the decoders in sequence. Keep draining each pipe
        # until EOF so an in-flight raw frame cannot block FFmpeg on shutdown.
        with decoder.stdout as output:
            while True:
                data = read_exact(output, 80 * 45 * 3)
                if not frames.stop.is_set():
                    frames.frame(Image.frombytes('RGB', (80, 45), data))
    return worker


def read_preview(web, code):
    def worker(frames):
        # The reader owns both the response and connection until its final
        # complete JPEG. Closing a chunked response from another thread races
        # HTTPResponse.read() and can obscure actual teardown failures.
        with closing(HTTPConnection('127.0.0.1', web, timeout=6)) as conn:
            conn.request('GET', '/api/preview?source=cam%2Fmain&format=mjpeg&quality=compact',
                         headers={'Authorization': 'Bearer ' + code})
            response = conn.getresponse()
            if response.status != 200:
                raise RuntimeError('preview was rejected')
            message = Message()
            message['content-type'] = response.headers['Content-Type']
            boundary = b'--' + message.get_boundary().encode()
            while not frames.stop.is_set():
                line = response.readline(2048).strip()
                if line == boundary + b'--':
                    return
                if line != boundary:
                    raise EOFError('invalid MJPEG part boundary')
                headers = {}
                for _ in range(32):
                    line = response.readline(2048)
                    if line == b'\r\n':
                        break
                    key, value = line.split(b':', 1)
                    headers[key.lower()] = value.strip()
                length = int(headers[b'content-length'])
                if not 0 < length <= 2 << 20:
                    raise ValueError('unexpected JPEG length')
                with Image.open(io.BytesIO(read_exact(response, length))) as image:
                    frames.frame(image.convert('RGB').resize((80, 45)))
                if read_exact(response, 2) != b'\r\n':
                    raise ValueError('unexpected JPEG part terminator')
    return worker


def api(web, code, endpoint, document=None, expected=200):
    connection = HTTPConnection('127.0.0.1', web, timeout=3)
    headers = {'Authorization': 'Bearer ' + code, 'Origin': f'http://127.0.0.1:{web}'}
    try:
        if document is None:
            connection.request('GET', endpoint, headers=headers)
        else:
            headers['Content-Type'] = 'application/json'
            connection.request('POST', endpoint, body=json.dumps(document), headers=headers)
        with connection.getresponse() as response:
            if response.status != expected:
                raise RuntimeError(f'{endpoint}: HTTP {response.status}')
            return json.load(response)
    finally:
        connection.close()


def log(event, **fields):
    print(json.dumps({'event': event, **fields}, ensure_ascii=False, sort_keys=True), flush=True)


def switch_scene(web, code, streams, cycle, selected):
    before = [stream.snapshot()[selected] for stream in streams]
    activation = time.monotonic()
    api(web, code, '/api/director', {'action': 'trigger', 'source': 'cam', 'filter': 'main',
                                   'mode': 'set', 'id': f'{cycle}-{selected}', 'scene': selected})
    for stream, count in zip(streams, before):
        until(lambda: stream.snapshot()[selected] >= count + 2, 8,
              f'{selected} pixels missing from {stream.name}')
    log('switch', cycle=cycle, scene=selected, two_frames_ms=round((time.monotonic() - activation) * 1000))


def add_replay(doc, token):
    mask = [{'width_percent': 24, 'height_percent': 30}]
    doc['sources'].append({
        'id': 'review',
        'composite': {'sources': ['cam', 'cam'], 'layout': 'free', 'width': 320, 'height': 180, 'fps': 10,
                      'bitrate_kbps': 600, 'tile_transforms': [
                          {'privacy_masks': mask},
                          {'x_percent': 50, 'y_percent': 50, 'width_percent': 50, 'height_percent': 50,
                           'delay_seconds': 1, 'privacy_masks': mask}]},
        'rtsp_outputs': [{'path': 'review', 'username': 'reader', 'password': token}],
    })


def recorder_channel(config, enabled):
    channel = {'id': 'detail', 'channel_id': 'local-detail', 'width': 320, 'height': 180, 'filter': 'main'}
    channel['recording'] = {'directory': str(config.parent / 'recordings'), 'loop_segment_seconds': 6,
                            'pre_event_seconds': 3, 'post_event_seconds': 3, 'ring_max_mib': 1,
                            'max_mib': 4, 'max_files': 6, 'disabled': not enabled}
    return channel


def toggle_recorder(config, doc, web, code, enabled):
    doc['sources'][0]['virtual_channels'] = [recorder_channel(config, enabled)]
    temporary = config.with_suffix('.tmp')
    temporary.write_text(json.dumps(doc))
    temporary.replace(config)

    def applied():
        recording = (api(web, code, '/api/status')['recordings'] or {}).get('cam#detail')
        return recording and recording['ring_bytes'] > 0 if enabled else not recording

    until(applied, 10, 'virtual recorder state did not follow the watched configuration')


def check_recording(directory, cycle):
    files = list(directory.rglob('*.ps'))
    events = [path for path in files if path.name.startswith('event-')]
    disk = sum(path.stat().st_size for path in files)
    if len(files) > 6 or disk > 4 << 20 or any(directory.rglob('*.partial')):
        raise RuntimeError('recording disk budget or finalization failed')
    if not events or not any(path.name.startswith('loop-') for path in files):
        raise RuntimeError('missing finalized event or loop recording')
    latest = max(events, key=lambda path: path.stat().st_mtime_ns)
    decoded = subprocess.run(['ffmpeg', '-nostdin', '-loglevel', 'error', '-threads', '1', '-filter_threads', '1',
                              '-i', str(latest), '-an', '-vf', 'scale=80:45', '-pix_fmt', 'rgb24', '-vsync', '0',
                              '-frames:v', '80', '-threads', '1', '-f', 'rawvideo', 'pipe:1'], env=CHILD_ENV,
                             stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10, check=True).stdout
    stride = 80 * 45 * 3
    if len(decoded) % stride or len(decoded) < 40 * stride:
        raise RuntimeError('event is missing pre-roll or post-roll video')
    previous = None
    for offset in range(0, len(decoded), stride):
        frame = decoded[offset:offset + stride]
        if frame == previous or max(Image.frombytes('RGB', (80, 45), frame).getpixel((6, 6))) > 28:
            raise RuntimeError('frozen or unmasked event recording')
        previous = frame
    log('recording', cycle=cycle, files=len(files), disk_bytes=disk, event_frames=len(decoded) // stride)


RELEASE_COUNTS = ('goroutines', 'handles', 'open_fds', 'open_sockets', 'network_endpoints')
TREND_COUNTERS = ('cpu_percent', 'rss_mib', 'private_mib', 'private_rss_mib', 'anonymous_rss_mib', 'peak_rss_mib', 'peak_private_mib',
                  'live_heap_mib', 'gc_live_mib', 'heap_released_mib', 'heap_free_mib', 'heap_unused_mib',
                  'heap_stacks_mib', 'heap_alloc_mib_per_second', 'go_retained_mib', 'runtime_sys_mib',
                  'threads', 'gc_cycles', 'gc_pause_ms_total', *RELEASE_COUNTS)


def monitor_recovery(baseline, resources):
    # Normalized to a warm idle sample because HTTP, the listener and the
    # encoder runtime may initialize lazily. Thread and memory peaks can stay
    # elevated even when subscription-owned resources have been released.
    exceeded = {key: resources[key] - baseline[key] for key in RELEASE_COUNTS
                if key in resources and key in baseline and resources[key] > baseline[key]}
    if exceeded:
        raise RuntimeError(f'active resources remain above warm idle: {exceeded}')


def run(args, stack):
    directory = Path(stack.enter_context(tempfile.TemporaryDirectory(prefix='streambridge-loopback-')))
    source, source_http, rtsp, web = set_ports()
    token = secrets.token_hex(16)
    camera_token = secrets.token_hex(16)
    code_file = directory / 'code'
    camera = start_process(stack, [args.gateway, 'test-source', '--listen', f'127.0.0.1:{source_http}',
                                   '--rtsp-listen', f'127.0.0.1:{source}', '--token', camera_token])
    config = directory / 'gateway.yaml'
    doc = {
        'rtsp_listen': f'127.0.0.1:{rtsp}', 'log_level': 'error', 'max_procs': 2,
        'filters': [{'id': 'main', 'width': 320, 'height': 180, 'fps': 10, 'gop': 10, 'bitrate_kbps': 500,
                     'layers': [{'type': 'mask', 'x': 8, 'y': 8, 'width': 40, 'height': 40}],
                     'director_scenes': [scene('green', '#00ff00'), scene('red', '#ff0000')]}],
        'sources': [{'id': 'cam', 'url': f'rtsp://streambridge-test:{camera_token}@127.0.0.1:{source}/test/live',
                     'rtsp_transport': 'tcp', 'on_demand': True, 'idle_timeout_seconds': 5,
                     'rtsp_outputs': [{'path': 'raw', 'username': 'reader', 'password': token},
                                      {'path': 'filtered', 'filter': 'main', 'username': 'reader', 'password': token}]}],
    }
    if args.pip_recording:
        add_replay(doc, token)
        doc['sources'][0]['virtual_channels'] = [recorder_channel(config, False)]
    config.write_text(json.dumps(doc))
    command = [args.gateway, 'run', '--web', '--web-listen', '127.0.0.1', '--web-port', str(web), '--config', str(config),
               '--web-code-file', str(code_file)]
    if args.pip_recording:
        command.append('--watch')
    launched = time.monotonic()
    gateway = start_process(stack, command)
    until(lambda: code_file.exists() or gateway.poll() is not None, 8, 'gateway never wrote its temporary code')
    if not code_file.exists():
        raise RuntimeError(f'gateway exited during setup ({gateway.returncode})')
    code = code_file.read_text().strip()
    started = time.monotonic()
    previous = {}
    peaks = {}
    child_peaks = {}
    os_peaks = {}
    sample_processes = (portable_sampler(gateway.pid) if args.portable_process else
                        lambda: (None, ffmpeg_children(gateway.pid)))

    def sample(phase, cycle):
        status = api(web, code, '/api/status')
        os_gateway, children = sample_processes()
        now = time.monotonic()
        for child in children:
            identity = (child['pid'], child['start_ticks'])
            if identity in previous:
                old_time, old_cpu = previous[identity]
                child['cpu_percent'] = round(100 * (child['cpu_seconds'] - old_cpu) / (now - old_time), 2)
        previous.clear()
        previous.update({(c['pid'], c['start_ticks']): (now, c['cpu_seconds']) for c in children})
        inp = next(src for src in status['sources'] if src['id'] == 'cam')
        recording = (status['recordings'] or {}).get('cam#detail')
        resources = status['resources']
        for key in TREND_COUNTERS:
            if key in resources:
                peaks[key] = max(peaks.get(key, 0), resources[key])
        for key in ('rss_mib', 'private_mib', 'anonymous_rss_mib', 'cpu_percent', 'threads', 'handles'):
            if children and all(key in child for child in children):
                child_peaks[key] = max(child_peaks.get(key, 0), sum(child[key] for child in children))
        child_peaks['count'] = max(child_peaks.get('count', 0), len(children))
        independent = {}
        if os_gateway is not None:
            independent['os_gateway'] = os_gateway
            for key in TREND_COUNTERS:
                if key in os_gateway:
                    os_peaks[key] = max(os_peaks.get(key, 0), os_gateway[key])
        preview = status['preview_decoders']
        log('resources', mode=phase, cycle=cycle, elapsed_s=round(now - started, 2),
            gateway=resources, children=children, state=inp['state'], input_frames=inp.get('video_frames', 0),
            sessions=inp['sessions'], preview=preview, processing=status['processing'], recording=recording,
            au_queue=inp.get('au_queue'), input_kbps=inp.get('kbps'), **independent)
        if recording and (recording['ring_bytes'] > 1 << 20 or recording['error_count'] or
                          recording['ring_overflows'] or recording['queue_overflows']):
            raise RuntimeError('recorder reported overflow or failure')
        if args.raw_only and (children or preview['active'] or
                              any(item['starts'] or item['state'] != 'idle' for item in status['processing'])):
            raise RuntimeError('raw passthrough unexpectedly started a media worker')
        released = (inp['state'] == 'idle' and not inp['sessions'] and not children and not preview['active'] and not
                    preview.get('viewers') and not recording and all(item['state'] == 'idle' for item in status['processing']))
        return released, resources

    log('start', cycles=args.cycles, cold_idle_s=args.cold_idle, active_s=args.active, idle_s=args.idle,
        raw_only=args.raw_only, pip_recording=args.pip_recording, cold_sample_s=args.cold_sample,
        platform=sys.platform, kernel=platform.release(), portable_process=args.portable_process,
        script_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
        gateway_sha256=hashlib.sha256(Path(args.gateway).read_bytes()).hexdigest(),
        affinity=sorted(os.sched_getaffinity(0)) if hasattr(os, 'sched_getaffinity') else None)
    try:
        _, start_idle = sample('cold', 0)
    except OSError:
        time.sleep(1)
        _, start_idle = sample('cold', 0)
    cold_idle = start_idle
    log('ready', startup_ms=round((time.monotonic() - launched) * 1000))
    # Keep samples on the same monotonic timeline across a long run. Skip
    # missed intervals instead of hammering the process to catch up.
    idle_until = started + args.cold_idle
    while (now := time.monotonic()) < idle_until:
        next_index = int((now - started) / args.cold_sample) + 1
        deadline = min(idle_until, started + next_index * args.cold_sample)
        time.sleep(max(0, deadline - now))
        released, cold_idle = sample('cold_idle', 0)
        if not released:
            raise RuntimeError('idle gateway unexpectedly acquired media resources')
    warm_idle = None
    idle_min = {}
    idle_max = {}
    for cycle in range(1, args.cycles + 1):
        if camera.poll() is not None:
            raise RuntimeError('loopback camera exited')
        with ExitStack() as viewers:
            raw = Frames(read_rtsp(viewers, rtsp, 'raw', token), 'raw RTSP')
            streams = [raw]
            phases = ['raw']
            if args.pip_recording:
                streams.append(Frames(read_rtsp(viewers, rtsp, 'review', token), 'PiP RTSP', ((6, 6), (45, 26))))
                phases = ['record', 'event']
            elif not args.raw_only:
                streams.append(Frames(read_rtsp(viewers, rtsp, 'filtered', token), 'filtered RTSP'))
                streams.append(Frames(read_preview(web, code), 'HTTP MJPEG'))
                phases = ['green', 'red']
            for stream in streams:
                stream.thread.start()
            try:
                for stream in streams:
                    until(lambda: stream.snapshot()['changes'] >= 6, 9, f'no changing pixels on {stream.name}')
                    stream.healthy()
                active_start = time.monotonic()
                for index, phase in enumerate(phases, start=1):
                    if phase == 'record':
                        toggle_recorder(config, doc, web, code, True)
                    elif phase == 'event':
                        api(web, code, '/api/recording/trigger', {'source': 'cam#detail'}, expected=202)
                    elif phase != 'raw':
                        switch_scene(web, code, streams[1:], cycle, phase)
                    deadline = active_start + args.active * index / len(phases)
                    while time.monotonic() < deadline:
                        for stream in streams:
                            stream.healthy()
                        sample('active_' + phase, cycle)
                        time.sleep(max(0, min(5, deadline - time.monotonic())))
                if args.pip_recording:
                    toggle_recorder(config, doc, web, code, False)
                    check_recording(directory / 'recordings', cycle)
                for stream in streams:
                    stream.healthy()
                    data = stream.snapshot()
                    log('media', cycle=cycle, stream=stream.name, **data)
                    if data['changes'] < 12 or data['max_change_gap_ms'] > 2500:
                        raise RuntimeError(f'continuity check failed for {stream.name}')
                    if stream is not raw and data['mask_dark'] != data['frames']:
                        raise RuntimeError(f'privacy mask check failed for {stream.name}')
            finally:
                for stream in streams:
                    stream.stop.set()
        for stream in streams:
            stream.thread.join(timeout=7)
            if stream.thread.is_alive():
                raise RuntimeError(f'{stream.name} reader failed to terminate')
            if stream.error:
                raise RuntimeError(f'{stream.name} cleanup raised {stream.error}')
        idle_start = time.monotonic()
        deadline = idle_start + args.idle
        settled = False
        while True:
            released, resources = sample('idle', cycle)
            if not settled and released:
                settled = True
                log('reclaimed', cycle=cycle, idle_s=round(time.monotonic() - idle_start, 2))
            if settled and not released:
                raise RuntimeError('gateway reacquired media without a new subscription')
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            time.sleep(min(5, remaining))
        if not settled:
            raise RuntimeError('gateway retained child processes or input after idle grace')
        if warm_idle is None:
            warm_idle = resources
        else:
            monitor_recovery(warm_idle, resources)
        delta = {key: round(resources[key] - warm_idle[key], 4) for key in TREND_COUNTERS
                 if key in resources and key in warm_idle}
        log('idle_end', cycle=cycle, gc_after_warm=resources['gc_cycles'] - warm_idle['gc_cycles'],
            change_from_warm=delta)
        for key in TREND_COUNTERS:
            if key in resources:
                idle_min[key] = min(idle_min.get(key, resources[key]), resources[key])
                idle_max[key] = max(idle_max.get(key, resources[key]), resources[key])
    released, final = sample('final_idle', args.cycles)
    if not released:
        raise RuntimeError('gateway media remained active in the final sample')
    independent = {'os_gateway_sampled_peak': os_peaks} if os_peaks else {}
    log('trend', start_idle=start_idle, cold_idle=cold_idle, first_recovered=warm_idle, final_idle=final,
        sampled_peak=peaks, recovered_min=idle_min, recovered_max=idle_max, child_sampled_peak=child_peaks,
        **independent)
    return round(time.monotonic() - started, 2)


def set_ports():
    with ExitStack() as stack:
        ports = []
        for _ in range(4):
            listener = stack.enter_context(socket.socket())
            listener.bind(('127.0.0.1', 0))
            ports.append(listener.getsockname()[1])
        return ports


def scene(name, color):
    return {'id': name, 'name': name, 'audio': 'camera',
            'layers': [{'type': 'box', 'x': 26, 'y': 98, 'width': 40, 'height': 40, 'size': 16, 'color': color}]}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('gateway', help='absolute path to the prebuilt Standard binary')
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument('--raw-only', action='store_true', help='read only the passthrough route and verify no workers start')
    modes.add_argument('--pip-recording', action='store_true', help='delay one tile and hot-toggle a masked virtual recorder')
    parser.add_argument('--cycles', type=int, default=10, help='subscription cycles, 0 for idle only')
    parser.add_argument('--cold-idle', type=int, default=3, help='seconds to sample the gateway before subscribing')
    parser.add_argument('--cold-sample', type=int, default=30, help='seconds between cold-idle status requests')
    parser.add_argument('--active', type=int, default=120, help='seconds per active phase')
    parser.add_argument('--idle', type=int, default=60, help='seconds per idle phase, at least 22')
    parser.add_argument('--portable-process', action='store_true', help='sample the gateway and FFmpeg children independently with psutil')
    args = parser.parse_args()
    args.portable_process |= not sys.platform.startswith('linux')
    if args.portable_process:
        try:
            import psutil  # noqa: F401
        except ImportError:
            parser.error('install psutil for portable FFmpeg process sampling')
    if args.pip_recording and not 24 <= args.active <= 48:
        parser.error('use --active 24 to 48 seconds to retain the event under the test file quota')
    if args.cycles < 0 or args.cold_idle < 1 or args.cold_sample < 1 or args.active < 12 or args.idle < 22:
        parser.error('expected cycles >= 0, cold-idle and cold-sample >= 1 s, active >= 12 s and idle >= 22 s')
    with ExitStack() as stack:
        elapsed = run(args, stack)
    log('pass', elapsed_s=elapsed)

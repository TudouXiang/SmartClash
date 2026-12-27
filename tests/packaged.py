"""Smoke-test the two portable Windows programs using an isolated profile.

Run from SmartClash: python -B tests/packaged.py --report output.json
Requires an interactive Windows session. Sends window messages only to the
desktop process launched from this test's private directory.
"""
from __future__ import annotations

import argparse
from contextlib import contextmanager
import ctypes as ct
from ctypes import wintypes as wt
import http.client
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import tempfile
import time
import winreg

ROOT = Path(__file__).resolve().parents[1]
API = '/api/smartclash'
SECRET = secrets.token_hex(24)
RESULTS = []
TRAY = 'SmartClash.Native.Tray'
WM_CLOSE = 0x0010

kernel = ct.WinDLL('kernel32', use_last_error=True)
user = ct.WinDLL('user32', use_last_error=True)
enum_callback = ct.WINFUNCTYPE(wt.BOOL, wt.HWND, wt.LPARAM)
user.EnumWindows.argtypes = [enum_callback, wt.LPARAM]
user.GetWindowThreadProcessId.argtypes = [wt.HWND, ct.POINTER(wt.DWORD)]
user.GetWindowTextW.argtypes = user.GetClassNameW.argtypes = [wt.HWND, wt.LPWSTR, ct.c_int]
user.IsWindowVisible.argtypes = [wt.HWND]
user.PostMessageW.argtypes = [wt.HWND, wt.UINT, wt.WPARAM, wt.LPARAM]
kernel.OpenEventW.argtypes = [wt.DWORD, wt.BOOL, wt.LPCWSTR]
kernel.OpenEventW.restype = wt.HANDLE
kernel.CloseHandle.argtypes = [wt.HANDLE]


class ProcessEntry(ct.Structure):
    _fields_ = [('size', wt.DWORD), ('usage', wt.DWORD), ('pid', wt.DWORD),
                ('heap', ct.c_size_t), ('module', wt.DWORD), ('threads', wt.DWORD),
                ('parent', wt.DWORD), ('priority', wt.LONG), ('flags', wt.DWORD),
                ('name', wt.WCHAR * wt.MAX_PATH)]


kernel.CreateToolhelp32Snapshot.argtypes = [wt.DWORD, wt.DWORD]
kernel.CreateToolhelp32Snapshot.restype = wt.HANDLE
kernel.Process32FirstW.argtypes = kernel.Process32NextW.argtypes = [wt.HANDLE, ct.POINTER(ProcessEntry)]


def children(*pids):
    """Only return the test desktops' own Web backend children."""
    snapshot = kernel.CreateToolhelp32Snapshot(2, 0)  # TH32CS_SNAPPROCESS
    if snapshot == wt.HANDLE(-1).value:
        raise ct.WinError(ct.get_last_error())
    found = set()
    try:
        row = ProcessEntry(size=ct.sizeof(ProcessEntry))
        more = kernel.Process32FirstW(snapshot, ct.byref(row))
        while more:
            if row.parent in pids and row.name.lower() == 'smartclash-web.exe':
                found.add(row.pid)
            more = kernel.Process32NextW(snapshot, ct.byref(row))
        if ct.get_last_error() != 18:  # ERROR_NO_MORE_FILES
            raise ct.WinError(ct.get_last_error())
    finally:
        kernel.CloseHandle(snapshot)
    return found


def owner(hwnd):
    pid = wt.DWORD()
    user.GetWindowThreadProcessId(hwnd, ct.byref(pid))
    return pid.value


def windows(proc, tray=False, visible=None):
    """Filter by PID before reading any title, including other SmartClash instances."""
    if proc.poll() is not None:
        raise RuntimeError(f'Native desktop exited with status {proc.returncode}')
    found = []

    @enum_callback
    def visit(hwnd, _):
        if owner(hwnd) != proc.pid:
            return True
        buf = ct.create_unicode_buffer(256)
        user.GetClassNameW(hwnd, buf, len(buf))
        if (buf.value == TRAY) != tray or buf.value == '#32770':
            return True
        user.GetWindowTextW(hwnd, buf, len(buf))
        if buf.value == 'SmartClash' and (visible is None or bool(user.IsWindowVisible(hwnd)) == visible):
            found.append(hwnd)
        return True

    if not user.EnumWindows(visit, 0):
        raise ct.WinError(ct.get_last_error())
    return found


def close_window(proc, hwnd):
    if proc.poll() is not None or owner(hwnd) != proc.pid:
        raise RuntimeError('Refusing to close an unowned window')
    if not user.PostMessageW(hwnd, WM_CLOSE, 0, 0):
        raise ct.WinError(ct.get_last_error())


def check(condition, name):
    RESULTS.append(dict(name=name, status='passed' if condition else 'failed'))
    if not condition:
        raise AssertionError(name)
    print('PASS', name, flush=True)


def registry(path, key):
    try:
        with winreg.OpenKey(winreg.HKEY_CURRENT_USER, path) as handle:
            return winreg.QueryValueEx(handle, key)[0]
    except FileNotFoundError:
        return None


def proxy_snapshot():
    settings = r'Software\Microsoft\Windows\CurrentVersion\Internet Settings'
    return tuple(registry(settings, k) for k in ('ProxyEnable', 'ProxyServer', 'AutoConfigURL'))


def free_port():
    # A crash-recovery lease for another desktop must never be ours.
    saved = registry(r'Software\SmartClash\Desktop', 'RestoreProxy')
    while True:
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        if str(port) in str(saved):
            continue
        event = kernel.OpenEventW(0x100000, False, rf'Local\SmartClash.Activate.{port}')
        if event:
            kernel.CloseHandle(event)
            continue
        if ct.get_last_error() != 2:  # ERROR_FILE_NOT_FOUND
            raise ct.WinError(ct.get_last_error())
        return port


def request(port, path=API, body=None, headers=None, status=200):
    # HTTPConnection uses neither the user's proxy nor automatic redirects.
    conn = http.client.HTTPConnection('127.0.0.1', port, timeout=6)
    try:
        conn.request('GET' if body is None else 'POST', path,
                     body=json.dumps(body).encode() if body is not None else None,
                     headers={'X-Orbit': '1', 'Content-Type': 'application/json'} if headers is None else headers)
        response = conn.getresponse()
        raw = response.read()
        if response.status != status:
            raise AssertionError(f'{path} HTTP {response.status}, expected {status}')
        if path.startswith(API):
            if any(x in raw for x in (SECRET.encode(), b'private-fixture.invalid', b'"password":',
                                      b'"proxy":', b'"server":', b'"url":')):
                raise AssertionError('public API exposed a private node attribute')
            if 'no-store' not in response.getheader('Cache-Control', ''):
                raise AssertionError('metadata is cacheable')
        if status != 200:
            return None
        return json.loads(raw) if path.startswith(API) or path == '/desktop-status' else raw
    finally:
        conn.close()


def wait_for(predicate, message, timeout=24):
    limit = time.monotonic() + timeout
    while time.monotonic() < limit:
        if predicate():
            return
        time.sleep(.15)
    raise TimeoutError(message)


def ready(port):
    try:
        return request(port, '/ready').strip() == b'smartclash-v1'
    except OSError:
        return False


def exercise(port, label):
    state = request(port)
    status = request(port, '/desktop-status')
    check(not state['running'] and not state['enabled'] and not state['core'] and
          status == {'port': state['preferences']['port'], 'running': False},
          label + ' · 未经确认不会启用代理')
    # The stamp can change on a 15-second boundary even without user edits.
    for _ in range(3):
        stamp = request(port)['stamp']
        if request(port, API + '?since=' + stamp) == {'unchanged': True}:
            break
    else:
        raise AssertionError('No conditional poll returned unchanged')
    check(True, label + ' · 无变更时不重复发送节点清单')
    html = request(port, '/')
    check(b'SmartClash' in html and b'smartclash-root' in html, label + ' · 首页加载')
    request(port, headers={}, status=403)
    request(port, headers={'X-Orbit': '1', 'Origin': 'https://example.invalid'}, status=403)
    request(port, headers={'X-Orbit': '1', 'Host': 'example.invalid'}, status=403)
    request(port, headers={'X-Orbit': '1', 'Sec-Fetch-Site': 'cross-site'}, status=403)
    check(True, label + ' · 校验来源、主机及管理请求头')
    revision = state['revision']
    fixture = f"""proxies:
  - {{name: '东京 01', type: ss, server: a.private-fixture.invalid, port: 8443, password: {SECRET}, cipher: aes-256-gcm, udp: true}}
  - {{name: 'Phoenix 02', type: trojan, server: b.private-fixture.invalid, port: 443, password: {SECRET}}}
"""
    stage = request(port, body=dict(revision=revision, op='preview', name=label, data=fixture))
    check(stage['sources'][0]['count'] == 2 and request(port)['revision'] == revision,
          label + ' · 预览两个本地节点，不修改现有配置')
    request(port, body=dict(revision=revision, op='apply', ticket='invalid'), status=400)
    applied = request(port, body=dict(revision=revision, op='apply', ticket=stage['ticket']))
    request(port, body=dict(revision=revision, op='apply', ticket=stage['ticket']), status=409)
    check(request(port, API + '?since=' + stamp)['revision'] == applied['revision'],
          label + ' · 旧版本标记可拉取新配置')
    ids = {n['id'] for n in applied['sources'][-1]['nodes']}
    check(applied['revision'] != revision and len(ids) == 2 and ids.issubset(
          applied['members'][applied['groups'][0]['id']]), label + ' · 确认导入并拒绝过期修改')
    request(port, API + '?live=1')
    plan = request(port, API + '?host=203.0.113.9')
    check(ids.issubset(plan['ids']) and not plan['direct'] and
          request(port, API + '?host=127.0.0.1')['direct'],
          label + ' · 混合分组、直连保护及凭据脱敏')
    return applied['revision']


@contextmanager
def launch(folder, env, *args):
    proc = subprocess.Popen([folder / args[0], *args[1:]], cwd=folder, env=env,
                            stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                            creationflags=subprocess.CREATE_NO_WINDOW)
    try:
        yield proc
    finally:
        proc.stdin.close()
        if proc.poll() is None:
            proc.terminate()
            proc.wait(timeout=12)


def exercise_native(folder, env, port, proc):
    wait_for(lambda: windows(proc, tray=True), '托盘窗口未创建')
    tray, = windows(proc, tray=True)
    check(not windows(proc), '原生桌面 · 托盘启动不创建主窗口')
    backend = children(proc.pid)
    check(len(backend) == 1, '原生桌面 · 仅启动一个独立 Web 子进程')
    revision = request(port)['revision']

    # A closed renderer must be recreated without restarting the Web host.
    for label in ('首次唤醒', '再次唤醒'):
        with launch(folder, env, 'SmartClash.exe') as duplicate:
            check(duplicate.wait(timeout=15) == 0, f'原生桌面 · {label}时第二进程自动退出')
            wait_for(lambda: windows(proc, visible=True), '未能在原进程创建 SmartClash 主窗口')
            main, = windows(proc, visible=True)
            check(windows(proc) == [main], f'原生桌面 · {label}只显示一个 SmartClash 主窗口')
            check(children(proc.pid, duplicate.pid) == backend and request(port)['revision'] == revision,
                  f'原生桌面 · {label}沿用同一后台和配置')
            close_window(proc, main)
            wait_for(lambda: not windows(proc), '关闭后主窗口未销毁')
            check(tray in windows(proc, tray=True) and children(proc.pid) == backend and ready(port),
                  f'原生桌面 · {label}后关窗销毁界面，托盘和后台保留')
    return tray


def attach_existing(folder, env, port, revision):
    # A pre-existing Web host must survive exit from a tray that attached to it.
    with launch(folder, env, 'SmartClash.exe', '--tray') as client:
        wait_for(lambda: windows(client, tray=True), '未能在已有 Web 服务旁启动桌面托盘')
        time.sleep(1.5)  # allow one complete backend poll before checking ownership
        check(not windows(client) and not children(client.pid) and ready(port), '原生桌面 · 沿用独立启动的 Web 端')
        tray, = windows(client, tray=True)
        close_window(client, tray)
        check(client.wait(timeout=15) == 0 and request(port)['revision'] == revision,
              '原生桌面 · 退出后独立 Web 仍可使用')


def run_host(folder, home, desktop):
    label = '桌面端' if desktop else 'Web 端'
    cmd = ('SmartClash.exe', '--tray') if desktop else ('SmartClash-Web.exe', '--desktop')
    port = free_port()
    env = dict(os.environ, APPDATA=str(home), LOCALAPPDATA=str(home),
               SMARTCLASH_HOME=str(home), SMARTCLASH_PORT=str(port),
               SMARTCLASH_MIHOMO=str(home / 'test-only-missing.exe'))
    with launch(folder, env, *cmd) as proc:
        wait_for(lambda: proc.poll() is not None or ready(port), '启动超时')
        check(proc.poll() is None and ready(port), label + ' · 隔离端口已就绪')
        if desktop:
            check(len(request(port)['sources']) == 1, '桌面端 · 读取 Web 端保存的同一配置')
            tray = exercise_native(folder, env, port, proc)
        revision = exercise(port, label)
        saved = json.loads((home / 'smart.json').read_text(encoding='utf-8'))
        check(saved['revision'] == revision and not saved['enabled'], label + ' · 保存至隔离用户目录')
        if desktop:
            close_window(proc, tray)
        else:
            attach_existing(folder, env, port, revision)
            proc.stdin.close()
        check(proc.wait(timeout=15) == 0, label + ' · 正常退出')
        wait_for(lambda: not ready(port) and not children(proc.pid), '退出后后台仍在监听或未回收')
        check(True, label + ' · 仅测试实例退出，局部服务一并停止')


def main(args):
    before = proxy_snapshot()
    with tempfile.TemporaryDirectory(prefix='smartclash-package-') as tmp:
        work = Path(tmp)
        folder, home = work / 'dist', work / 'home'
        folder.mkdir()
        home.mkdir()
        # Prove the portable app works with just these two executables.
        for name in ('SmartClash.exe', 'SmartClash-Web.exe'):
            shutil.copy2(args.dist / name, folder / name)
        run_host(folder, home, False)
        run_host(folder, home, True)
        check(before == proxy_snapshot(), '系统代理配置保持不变')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--dist', type=Path, default=ROOT / 'dist')
    parser.add_argument('--report', type=Path)
    opts = parser.parse_args()
    try:
        main(opts)
    except Exception as exc:
        RESULTS.append(dict(name='packaged', status='failed', message=str(exc)))
        raise
    finally:
        if opts.report:
            opts.report.write_text(json.dumps(RESULTS, ensure_ascii=False), encoding='utf-8')

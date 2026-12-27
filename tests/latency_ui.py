"""Offline browser regression for node latency labels, sorting and connection logs.
Run with Python and Playwright for Chrome. All requests are fulfilled locally.
"""
from pathlib import Path
import re
import time
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright

WEB = Path(__file__).resolve().parents[1] / "web"


def exercise(browser):
    page = browser.new_page(timezone_id="Asia/Shanghai")
    errors = []
    page.on("pageerror", lambda err: errors.append(str(err)))
    samples = {}
    for idx, (reason, label) in enumerate([
        ("http_403", "HTTP 403"), ("http_503", "HTTP 503"), ("timeout", "请求超时"),
        ("dns", "DNS 失败"), ("tls", "TLS 失败"), ("connect", "连接失败"),
        ("core", "内核异常"), ("unknown", "测速失败"),
    ]):
        samples[str(idx)] = dict(fails=1, samples=1, history=[0], reason=reason,
                                 failure=label, ms=0, success=0)
    samples["spike"] = dict(ms=4900, median=23, fails=0, success=5, samples=5,
                            history=[22, 23, 24, 21, 4900])
    samples["normal"] = dict(ms=80, median=80, fails=0, success=1, samples=1, history=[80])
    for sample in samples.values():
        sample["at"] = int(time.time())
    data = dict(revision="demo", stamp="1", samples=samples, core=True,
                groups=[dict(id="g", name="测试线路", style="balance", limit=180)],
                preferences=dict(interval=60, port=17890, target="cloudflare", mode="auto"),
                chosen=dict(node="spike", group="g"), members={"g": list(samples)}, good={"g": 2},
                direct=0, proxied=0, failed=0, events=[], sources=[dict(id="s", name="模拟订阅",
                nodes=[dict(id=i, source="s", name="测试 "+i, type="ss") for i in samples])])

    device = 'DemoPC & <img src="invalid" onerror="throw Error()">'
    ipv6 = "2001:0db8:0123:0456:0789:abcd:ffff:1234"
    long_node = "🇯🇵日本高速03|BGP|" + "CUCM" * 20
    data["sources"][0]["nodes"].append(dict(id="long", source="s", name=long_node, type="ss"))
    data["events"] = [
        dict(at=1700000000, site="", ok=True, reason="系统事件"),
        dict(at=1700000001, site="legacy.example", ok=True, reason="直连成功", ms=21),
        dict(at=1700000002, site="example.org", source="local", network="tcp",
             port=8443, ok=True, reason="直连成功", ms=0),
        dict(at=1700000003, site="128.121.243.228", source="tailscale", network="udp",
             port=53, ok=False, reason="UDP 首次请求未获应答", ms=2006),
        dict(atMs=1700000004123, site=ipv6, source="tailscale", device=device, network="udp",
             port=443, node="long", ok=False, reason="UDP 首次请求未获应答", ms=2003),
    ]

    def respond(route):
        url = urlsplit(route.request.url)
        if url.hostname != "localhost":
            return route.abort()
        if url.path == "/api/smartclash":
            return route.fulfill(json=data)
        file = url.path.lstrip("/") or "index.html"
        if file in ("index.html", "smartclash.js", "smartclash.css", "mark.svg"):
            return route.fulfill(path=WEB / file)
        return route.abort()

    page.route("**/*", respond)
    page.goto("http://localhost/")
    labels = page.locator(".sc-lat")
    expect(labels).to_have_count(len(samples))
    for idx, sample in samples.items():
        button = page.locator(f'.sc-lat[data-id="{idx}"]')
        if sample["fails"]:
            expect(button).to_have_text(sample["failure"])
    for width in (1440, 820, 390, 320):
        page.set_viewport_size({"width": width, "height": 940})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 1"), width
    page.locator('[name="sort"]').select_option("delay")
    expect(labels.first).to_have_attribute("data-id", "spike")
    expect(labels.first).to_have_text("4900 ms")
    page.locator('.sc-node > button:first-child[data-sc="node"][data-id="0"]').click()
    expect(page.locator("dialog[open]")).to_contain_text("目标拒绝访问")
    page.keyboard.press("Escape")
    page.locator('.sc-node > button:first-child[data-sc="node"][data-id="spike"]').click()
    expect(page.locator("dialog[open]")).to_contain_text("中位数 23 ms")
    page.keyboard.press("Escape")
    page.get_by_role("button", name="线路诊断").click()
    records = page.locator(".sc-entry")
    expect(records).to_have_count(5)
    expect(records.first.locator("time")).to_have_text(re.compile(r"06:13:24$"))
    expect(records.first).to_contain_text("UDP 443 · 2003 ms")
    expect(records.first).to_contain_text("Tailscale · " + device)
    expect(records.first).to_contain_text(ipv6)
    expect(records.first).to_contain_text(long_node)
    expect(records.first.locator("img")).to_have_count(0)
    expect(records.nth(1)).to_contain_text("Tailscale · 未识别设备")
    expect(records.nth(2)).to_contain_text("本机")
    expect(records.nth(2)).to_contain_text("TCP 8443 · <1 ms")
    expect(records.nth(3)).to_contain_text("来源未知")
    expect(records.nth(3).locator("time")).to_have_text(re.compile(r"06:13:21$"))
    expect(records.last.locator(".sc-path")).to_have_text("")
    for width in (1440, 820, 621, 620, 390, 320):
        page.set_viewport_size({"width": width, "height": 940})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth + 1"), width
        assert records.evaluate_all("""entries => entries.every(row =>
            row.scrollWidth <= row.clientWidth + 1)"""), width
    query = page.get_by_role("searchbox", name="搜索连接记录")
    for text, count in (("tailscale", 2), ("demopc", 1), ("本机", 1), ("udp 443", 1),
                        ("CUCM", 1), ("8443", 1), (ipv6, 1), ("未获应答", 2), ("missing", 0), ("", 5)):
        query.fill(text)
        expect(records).to_have_count(count)
    assert not errors, errors
    page.close()


if __name__ == "__main__":
    with sync_playwright() as p:
        with p.chromium.launch(channel="chrome", headless=True) as browser:
            exercise(browser)
    print("PASS latency labels, node details, sorting, connection logs, search and responsive layout")

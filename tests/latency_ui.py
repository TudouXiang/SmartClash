"""Offline browser regression for node latency labels and median sorting.
Run with Python and Playwright for Chrome. All requests are fulfilled locally.
"""
from pathlib import Path
import time
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright

WEB = Path(__file__).resolve().parents[1] / "web"


def exercise(browser):
    page = browser.new_page()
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
    assert not errors, errors
    page.close()


if __name__ == "__main__":
    with sync_playwright() as p:
        with p.chromium.launch(channel="chrome", headless=True) as browser:
            exercise(browser)
    print("PASS latency labels, node details, sorting and responsive layout")

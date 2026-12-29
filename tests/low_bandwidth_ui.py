"""Offline browser regression for low-bandwidth views and incremental logs."""
from pathlib import Path
import time
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright

WEB = Path(__file__).resolve().parents[1] / "web"


def state(events, stamp="v.1", low_bandwidth=False, real_dns=False):
    return {
        "revision": "v",
        "stamp": stamp,
        "enabled": False,
        "running": False,
        "core": True,
        "chosen": {"node": "n", "group": "g", "why": "直连优先"},
        "direct": 0,
        "proxied": 0,
        "failed": 0,
        "events": events,
        "eventsNext": events[-1]["seq"] if events else 0,
        "samples": {"n": {"at": int(time.time()), "ms": 42, "success": 1, "samples": 1, "history": [42]}},
        "groups": [{"id": "g", "name": "测试线路", "style": "balance", "limit": 180, "auto": True}],
        "members": {"g": ["n"]},
        "good": {"g": 1},
        "rules": [],
        "preferences": {
            "interval": 60,
            "port": 17890,
            "mode": "auto",
            "target": "cloudflare",
            "timeout": 1500,
            "ttl": 5,
            "refresh": False,
            "sticky": True,
            "rounds": 2,
            "lowBandwidth": low_bandwidth,
            "realDNS": real_dns,
        },
        "sources": [{"id": "s", "name": "模拟订阅", "nodes": [{"id": "n", "source": "s", "name": "测试节点", "type": "ss"}]}],
    }


def exercise(browser):
    page = browser.new_page()
    requests = []
    full = state([{"seq": 1, "at": 1700000000, "site": "", "ok": True, "reason": "启动"}])
    full["eventsEpoch"] = "original"
    full["preferences"]["followExit"] = True
    full["exitRoute"] = dict(enabled=True, active=False, state="inactive", reason="未选择出口")
    full["healthStamp"] = "health-1"
    trace = dict(revision="v", stamp="v.2", eventsDelta=True, eventsEpoch="original", eventsNext=2,
                 events=[dict(seq=2, at=1700000001, site="local.example", ok=True, reason="新增记录")])

    def respond(route):
        url = urlsplit(route.request.url)
        query = parse_qs(url.query)
        if url.hostname != "localhost":
            return route.abort()
        if url.path == "/api/smartclash":
            requests.append(query)
            if route.request.method == "POST":
                body = route.request.post_data_json
                full["preferences"] = body["preferences"]
                return route.fulfill(json=full)
            if not query:
                return route.fulfill(json=full)
            if query.get("dnsPlan") == ["1"]:
                return route.fulfill(json=dict(revision="initial", protected=["ts.net"],
                    policy=dict(version=1, gatewayDomains=[], privateDomains=[])))
            if query.get("scope") == ["trace"]:
                return route.fulfill(json=trace)
            if query.get("scope") == ["settings"]:
                return route.fulfill(json={"revision": "v", "stamp": "v.1", "preferences": full["preferences"],
                                           "exitRoute": full["exitRoute"]})
            return route.fulfill(json=full)
        file = url.path.lstrip("/") or "index.html"
        if file in ("index.html", "smartclash.js", "smartclash.css", "mark.svg"):
            return route.fulfill(path=WEB / file)
        return route.abort()

    page.route("**/*", respond)
    page.goto("http://localhost/")
    expect(page.locator(".sc-lat")).to_have_count(1)
    page.get_by_role("button", name="设置").click()
    low = page.locator('input[name="lowBandwidth"]')
    real = page.locator('input[name="realDNS"]')
    interval = page.locator('input[name="interval"]')
    expect(low).not_to_be_checked()
    expect(real).not_to_be_checked()
    expect(interval).to_have_attribute("min", "15")
    low.check()
    expect(interval).to_have_attribute("min", "300")
    expect(interval).to_have_value("300")
    # The visual switch covers the native checkbox, so use the same click path
    # as a person using the page.
    low.evaluate("el => el.click()")
    expect(interval).to_have_attribute("min", "15")
    real.evaluate("el => el.click()")
    expect(low).not_to_be_checked()
    page.get_by_role("button", name="保存设置").click()
    expect(page.locator(".sc-toast")).to_have_text("设置已保存")
    assert full["preferences"]["realDNS"] is True
    assert full["preferences"]["lowBandwidth"] is False
    assert not page.evaluate("document.documentElement.scrollWidth > innerWidth + 1")
    low.evaluate("el => el.click()")
    page.get_by_role("button", name="保存设置").click()
    expect(page.locator(".sc-toast")).to_have_text("设置已保存")
    assert full["preferences"]["lowBandwidth"] and full["preferences"]["interval"] >= 300
    page.locator('.sc-tabs [data-id="trace"]').click()
    expect(page.locator(".sc-entry")).to_have_count(2)
    expect(page.locator(".sc-entry").first).to_contain_text("新增记录")
    assert requests[-1]["after"] == ["1"] and requests[-1]["epoch"] == ["original"]
    assert requests[-1]["delta"] == ["1"]
    trace.update(stamp="v.3", events=None, eventsDelta=False, eventsReset=True,
                 eventsNext=0, eventsEpoch="restarted")
    page.evaluate("smartClashDesk.refresh(true)")
    assert requests[-1]["after"] == ["2"]
    expect(page.locator(".sc-entry")).to_have_count(0)
    page.evaluate("smartClashDesk.refresh(true)")
    assert requests[-1]["after"] == ["0"] and requests[-1]["epoch"] == ["restarted"]
    with page.expect_response(lambda r: "scope=groups" in r.url):
        page.locator('.sc-tabs [data-id="groups"]').click()
    assert requests[-1]["health"] == ["health-1"]
    expect(page.locator(".sc-bars i")).to_have_count(1)
    page.locator('.sc-tabs [data-id="paths"]').click()
    page.locator('select[name=device]').select_option('desk')
    page.locator('[name=domain]').fill('work.example.org')
    expect(page.locator('#sc-path-preview')).to_contain_text('测试线路')
    for active in [True, False]:
        full['exitRoute'].update(active=active, state='active' if active else 'unknown',
                                 reason='已选出口' if active else '沿用原策略')
        page.evaluate('smartClashDesk.refresh(true)')
        expect(page.locator('#sc-path-preview')).to_contain_text('跳过本机节点' if active else '测试线路')
        expect(page.locator('[name=domain]')).to_have_value('work.example.org')
        assert requests[-1]['scope'] == ['settings'] and requests[-1]['delta'] == ['1']
    assert sum('dnsPlan' in query for query in requests) == 1
    page.close()


if __name__ == "__main__":
    with sync_playwright() as p:
        with p.chromium.launch(channel="chrome", headless=True) as browser:
            exercise(browser)
    print("PASS low-bandwidth settings and real-DNS option")

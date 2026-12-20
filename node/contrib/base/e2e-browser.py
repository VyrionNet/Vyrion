#!/usr/bin/env python3
"""Buy VYRN on the /swap page from a browser with a (mock) Base wallet.

Used by contrib/e2e-base.sh. The page runs unchanged in Chromium; the
wallet is a small EIP-1193 provider announced over EIP-6963 that forwards
calls to contrib/fakebase (its /dev wallet signs and sends; everything else
goes to the chain), the way a real wallet extension would.

usage: e2e-browser.py EXPLORER_URL FAKEBASE_URL BUYER_VYRION_ADDRESS OUT_DIR
"""
import json
import sys
import urllib.request

from playwright.sync_api import sync_playwright

EX, FB, BUYV, OUT = sys.argv[1:5]
DEV = {"eth_accounts", "eth_requestAccounts", "personal_sign", "eth_sendTransaction"}


def rpc(path, method, params):
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
    req = urllib.request.Request(FB + path, body, {"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.loads(r.read())


ACCOUNT = rpc("/dev", "eth_accounts", [])["result"][0]
urllib.request.urlopen(f"{FB}/faucet?addr={ACCOUNT}&eth=0.1&usdc=100").read()
print("browser wallet", ACCOUNT, "funded with 0.1 ETH and 100 USDC")

WALLET_JS = """
(() => {
  const listeners = {};
  const provider = {
    isTestWallet: true,
    async request({ method, params }) {
      if (method === 'wallet_switchEthereumChain' || method === 'wallet_addEthereumChain') return null;
      const r = JSON.parse(await window.__wallet(JSON.stringify({ method, params: params || [] })));
      if (r.error) { const e = new Error(r.error.message); e.code = r.error.code; throw e; }
      return r.result;
    },
    on(ev, fn) { (listeners[ev] = listeners[ev] || []).push(fn); },
    removeListener() {},
  };
  const info = { uuid: 'test-wallet-1', name: 'Test Wallet', rdns: 'test.wallet',
    icon: 'data:image/svg+xml,%3Csvg xmlns=%22http://www.w3.org/2000/svg%22 viewBox=%220 0 1 1%22%3E%3Crect width=%221%22 height=%221%22 fill=%22%230052ff%22/%3E%3C/svg%3E' };
  const announce = () => window.dispatchEvent(new CustomEvent('eip6963:announceProvider', { detail: Object.freeze({ info, provider }) }));
  window.addEventListener('eip6963:requestProvider', announce);
  announce();
})();
"""


def wallet(body):
    m = json.loads(body)
    path = "/dev" if m["method"] in DEV else "/"
    return json.dumps(rpc(path, m["method"], m["params"]))


def buy(page, coin, vyrn, pay_label, shot):
    page.get_by_role("tab", name=f"Pay with {coin}").click()
    page.locator(".bs-off button", has_text="Buy").first.click()
    page.fill("#bsAmt", vyrn)
    page.fill("#bsAddr", BUYV)
    print(" ", page.inner_text("#bsTotal"))
    page.screenshot(path=f"{OUT}/swap-{shot}-1-form.png", full_page=True)
    page.get_by_role("button", name="Sign and buy").click()
    page.get_by_role("button", name=pay_label).wait_for(timeout=120_000)
    print("  the seller locked the VYRN; paying")
    page.screenshot(path=f"{OUT}/swap-{shot}-2-pay.png", full_page=True)
    page.get_by_role("button", name=pay_label).click()
    page.get_by_text("Done.").wait_for(timeout=240_000)
    page.screenshot(path=f"{OUT}/swap-{shot}-3-done.png", full_page=True)
    print("  done:", page.inner_text("#bsNotice h2"))


errors = []
with sync_playwright() as p:
    b = p.chromium.launch()
    ctx = b.new_context(viewport={"width": 420, "height": 900}, device_scale_factor=2)
    ctx.expose_function("__wallet", wallet)
    ctx.add_init_script(WALLET_JS)
    page = ctx.new_page()
    page.on("pageerror", lambda e: errors.append(str(e)))
    page.on("console", lambda m: m.type == "error" and errors.append(m.text))
    page.goto(EX + "/swap")
    page.get_by_role("button", name="Test Wallet").click()
    page.locator(".bs-wallet .pill.ok").wait_for(timeout=10_000)
    page.locator(".bs-off").first.wait_for(timeout=20_000)
    page.screenshot(path=f"{OUT}/swap-0-offers.png", full_page=True)
    print("USDC purchase")
    buy(page, "USDC", "20", "Approve and pay 10 USDC", "usdc")
    page.get_by_role("button", name="Buy more").click()
    print("ETH purchase")
    buy(page, "ETH", "10", "Pay 0.004 ETH", "eth")
    b.close()
bad = [e for e in errors if "favicon" not in e]
if bad:
    print("page errors:", bad)
    sys.exit(1)
print("browser purchases OK")

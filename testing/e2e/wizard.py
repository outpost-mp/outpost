# Setup wizard (web/wizard.js): the rig's controller is past first-run (run.sh marks the wizard done), so it must not
# open by itself; Settings → Storage and backup → Run setup again opens it. Walks every step: name and color are
# saved and previewed, the models step, the first node (join command, the rig's node shown online), the starter model
# rows, privacy and updates (only changed values are sent), and the summary; Finish later closes it without saving.
# Models step: an NFS share (checked fields, the command, waiting, Change takes it off again) and a folder that is
# already mounted (connected, download here, add to library), used by the starter model step. Then Advanced setup from
# the summary: every step saves, the backup folder is offered on the network folder, Skip and Close change nothing.
# Light, dark and phone. Shots in $OUTPOST_E2E_DIR/shots/wizard/.
import asyncio, json, os, shutil, tempfile
from playwright.async_api import async_playwright
from pwlaunch import launch
E = os.environ.get("OUTPOST_E2E_DIR", ".") + "/"
S = E + "shots/wizard/"
os.makedirs(S, exist_ok=True)
U = "https://127.0.0.1:18460"
pw = open(E + "pw.txt").read().strip()

def check(c, msg):
    if not c: raise SystemExit("FAIL: " + msg)

async def nas(pg, api, share, scheme):
    shares = lambda: api("/api/model-shares")
    await pg.click("input[name=wz-keep][value=nas]")
    # Next without a share explains itself and stays
    await pg.click("[data-wz=next]")
    await pg.wait_for_selector("#wz-nas .error-msg")
    await pg.click("[data-wz-kind=nfs]")
    await pg.fill("#wz-nas-server", "192.0.2.20"); await pg.fill("#wz-nas-path", "volume1/models")
    await pg.click("[data-wz=nas-make]")
    check("starts with /" in await pg.inner_text("#wz-nas .error-msg"), "a relative NFS folder is refused")
    check(await pg.input_value("#wz-nas-server") == "192.0.2.20", "the fields are kept after an error")
    await pg.screenshot(path=S + "nas-form-" + scheme + ".png")
    await pg.fill("#wz-nas-server", "192.0.2.20:/volume1/wiz models"); await pg.fill("#wz-nas-path", "")
    await pg.click("[data-wz=nas-make]")
    cmd = await pg.inner_text("#wz-nas-cmd")
    check("share mount nfs '192.0.2.20:/volume1/wiz models' --name 'wiz-models'" in cmd and cmd.startswith("sudo '/usr/local/bin/outpost' "), "the command: " + cmd)
    if not os.path.exists("/usr/local/bin/outpost"):
        check("/usr/local/bin/outpost)" in await pg.inner_text("#wz-nas-update"), "a missing installed program is installed first")
    await pg.wait_for_function("() => /Waiting for the share/.test(document.getElementById('wz-nas-live').textContent)", timeout=15000)
    check(any(s["path"] == "/mnt/outpost/wiz-models" for s in (await (await shares()).json())["shares"]), "the folder was added")
    await pg.screenshot(path=S + "nas-wait-" + scheme + ".png")
    await pg.click("[data-wz=nas-test]")
    await pg.wait_for_selector("#wz-nas-live >> text=Not connected", timeout=30000)
    await pg.click("[data-wz=nas-change]")
    await pg.wait_for_selector("[data-wz=nas-make]")
    check(not (await (await shares()).json())["shares"], "Change takes an unconnected share off the list")
    # SMB asks for a user name
    await pg.click("[data-wz-kind=smb]")
    await pg.fill("#wz-nas-server", "\\\\nas\\models"); await pg.fill("#wz-nas-path", "")
    await pg.click("[data-wz=nas-make]")
    check("user name" in await pg.inner_text("#wz-nas .error-msg"), "SMB needs a user name")
    # a folder that is there already
    await pg.click("[data-wz-kind=dir]")
    await pg.fill("#wz-nas-dir", share)
    await pg.click("[data-wz=nas-make]")
    await pg.wait_for_selector("#wz-nas .wz-wait.ok", timeout=20000)
    check("1 model" in await pg.inner_text("#wz-nas-live"), "the model in the folder is counted")
    check(await pg.is_checked("[data-wz-nas=dl]") and await pg.is_checked("[data-wz-nas=auto]"), "both choices start selected")
    check(not (await (await shares()).json())["shares"][0]["downloads"], "nothing is saved before Next")
    await pg.click("[data-wz=nas-test]")
    await pg.wait_for_selector("#wz-nas-live >> text=Reading and writing both work", timeout=30000)
    check(os.listdir(share) == ["wiz-share-model.gguf"] or scheme != "light", "the test leaves nothing behind")
    await pg.screenshot(path=S + "nas-ok-" + scheme + ".png")

async def advanced(pg, ctx, api, share, scheme):
    st = lambda: api("/api/settings")
    await pg.click("[data-wz=advanced]")
    await pg.wait_for_selector("text=Power and memory")
    check(await pg.inner_text("#wza-idle button.on") == "1 hour", "the default idle time is shown")
    await pg.click("#wza-idle [data-v='4h']"); await pg.check("[data-wza=wake]")
    await pg.screenshot(path=S + "adv-power-" + scheme + ".png")
    await pg.click("[data-wz=next]")
    await pg.wait_for_selector("#wizard h1:text-is('Tasks')")
    s = await (await st()).json()
    check(s["idle_unload"] == "4h" and s["wake_for_work"] and not s["pooling_enabled"], "power step saved: %r" % s["idle_unload"])
    check(await pg.locator("[data-wza-exec]").first.is_checked(), "the rig's node allows commands")
    await pg.screenshot(path=S + "adv-tasks-" + scheme + ".png")
    # Skip leaves the step's settings alone, also after a change on screen
    await pg.click("#wza-sandbox [data-v=strict]")
    await pg.click("[data-wz=skip]")
    await pg.wait_for_selector("#wizard h1:text-is('Cloud and web')")
    check((await (await st()).json())["sandbox"] == "basic", "Skip saved the sandbox")
    await pg.click("[data-wz=back]")
    check(await pg.locator("#wza-sandbox button.on").get_attribute("data-v") == "basic", "Skip puts the choice back")
    await pg.click("[data-wz=next]")
    await pg.wait_for_selector("#wizard h1:text-is('Cloud and web')")
    await pg.check("[data-wza=web]")
    await pg.screenshot(path=S + "adv-cloud-" + scheme + ".png")
    await pg.click("[data-wz=next]")
    await pg.wait_for_selector("#wizard h1:text-is('Alerts')")
    s = await (await st()).json()
    check(s["chat_web_search"] and s["chat_search_with"] == "local", "web search uses the free search")
    check(not s["monthly_cap_usd"] and s["has_anthropic_key"], "an untouched cap is not sent and the saved key stays")
    await pg.fill("#wza-hook", "http://127.0.0.1:18700/hook")
    await pg.screenshot(path=S + "adv-alerts-" + scheme + ".png")
    await pg.click("[data-wz=next]")
    await pg.wait_for_selector("#wizard h1:text-is('Nightly backup')")
    check((await (await st()).json())["notify_webhook_url"] == "http://127.0.0.1:18700/hook", "the webhook is saved")
    await pg.check("[data-wza=backup]")
    check(await pg.input_value("#wza-dir") == share + "/outpost-backups", "the network folder is offered for backups")
    await pg.screenshot(path=S + "adv-backup-" + scheme + ".png")
    await pg.click("[data-wz=next]")
    if not (await (await st()).json())["has_backup_pass"]:
        await pg.wait_for_function("() => /passphrase/.test(document.getElementById('toast').textContent)", timeout=5000)
        await pg.fill("#wza-pass", "e2e-backup-pass")
        await pg.click("[data-wz=next]")
    await pg.wait_for_selector("text=Advanced setup is done")
    s = await (await st()).json()
    check(s["backup_enabled"] and s["backup_dir"] == share + "/outpost-backups", "the backup is saved")
    await pg.screenshot(path=S + "adv-done-" + scheme + ".png")
    check(await pg.evaluate("document.getElementById('wizard').scrollWidth <= innerWidth"), "sideways scroll")

async def main():
    # for the network folder steps: a folder with one model in it, away from the controller's data
    share = tempfile.mkdtemp(prefix="outpost-wiz-")
    src = next(os.path.join(d, f) for d, _, fs in os.walk(E + "ctl/models") for f in fs if f.endswith(".gguf"))
    shutil.copy(src, share + "/wiz-share-model.gguf")
    async with async_playwright() as p:
        b = await launch(p, executable_path=os.environ.get("OUTPOST_CHROMIUM") or None)
        for scheme, vp in [("light", {"width": 1280, "height": 860}), ("dark", {"width": 1280, "height": 860}), ("phone", {"width": 390, "height": 844})]:
            ctx = await b.new_context(viewport=vp, ignore_https_errors=True)
            await ctx.add_init_script("localStorage.setItem('outpost.theme','%s')" % ("light" if scheme == "phone" else scheme))
            await ctx.request.post(U + "/api/login", data=json.dumps({"password": pw}), headers={"content-type": "application/json"})
            api = lambda path: ctx.request.get(U + path)
            pg = await ctx.new_page()
            await pg.goto(U + "/#/chat"); await pg.wait_for_timeout(1500)
            check(await pg.is_hidden("#wizard"), "the wizard opened by itself on a controller that is past first run")
            s = await (await api("/api/settings")).json()
            check(s.get("setup_wizard_due") is False, "setup_wizard_due should be false: %r" % s.get("setup_wizard_due"))
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(1000)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=maint]').click()")
            await pg.click("#wiz-again")
            await pg.wait_for_selector("#wizard .wz-card h1")
            # 2 · Name: preview the color, then save
            check("Name this cluster" in await pg.inner_text("#wizard h1"), "step 1 heading")
            check("127.0.0.1:18460" in await pg.inner_text(".wz-addr"), "advertised address")
            await pg.fill("#wz-name", "Home lab")
            await pg.click("[data-wz-accent=teal]")
            await pg.wait_for_function("() => document.documentElement.getAttribute('data-accent') === 'teal'")
            await pg.screenshot(path=S + "name-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            await pg.wait_for_selector("text=Where models live")
            s = await (await api("/api/settings")).json()
            check(s["instance_name"] == "Home lab" and s["instance_accent"] == "teal", "name and color saved: %r %r" % (s["instance_name"], s["instance_accent"]))
            # 3 · Models: free disk shown, two choices, nothing changed means nothing sent
            await pg.wait_for_function("() => /free/.test(document.querySelector('.wz-sub').textContent)")
            check(await pg.locator(".wz-opt label.o").count() == 3, "three model choices")
            check("0 B" not in await pg.inner_text("#wz-free"), "free space")
            await pg.screenshot(path=S + "models-" + scheme + ".png")
            await nas(pg, api, share, scheme)
            await pg.click("[data-wz=next]")
            # 4 · First node: the join command and the rig's node online
            await pg.wait_for_selector("text=Add your first node")
            await pg.wait_for_function("() => /install|outpost/.test(document.getElementById('wz-cmd').textContent)", timeout=10000)
            await pg.wait_for_selector("#wz-live .wz-wait.ok", timeout=10000)
            check("online" in await pg.inner_text("#wz-live"), "node online line")
            await pg.screenshot(path=S + "node-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            sh = (await (await api("/api/model-shares")).json())["shares"]
            check(len(sh) == 1 and sh[0]["downloads"] and sh[0]["auto_add"], "Next saves both choices: %r" % sh)
            # 5 · Starter model: one row per online node, downloads go to the network folder
            await pg.wait_for_selector("text=Pick a starter model")
            await pg.wait_for_selector("#wz-live .wz-row", timeout=10000)
            await pg.wait_for_timeout(1500)
            if scheme == "light":  # the rig's node has its model, so the store-then-load path runs against a stubbed api()
                calls = await pg.evaluate('''async () => {
                    const real = window.api, calls = []; let polls = 0, seen = '';
                    window.api = async (p, o) => {
                        if (p === '/api/models' && o) { calls.push(p + ' ' + o.body); return {}; }
                        if (p === '/api/models') { if (polls++) return { models: [{ name: 'm1', status: 'ready' }] }; return { models: [{ name: 'm1', status: 'downloading', bytes_done: 25, bytes_total: 100 }] }; }
                        if (/load$/.test(p)) { calls.push(p + ' ' + o.body); return {}; }
                        return real(p, o);
                    };
                    const run = wizStoreLoad(state.nodes[0].id, 'm1');
                    await new Promise((r) => setTimeout(r, 500)); seen = wizModelLive(); await run;
                    window.api = real;
                    return { calls, seen, left: Object.keys(wiz.store).length };
                }''')
                check('"storage":"controller"' in calls["calls"][0] and "/load" in calls["calls"][1] and calls["left"] == 0, "stored on the network folder, then loaded: %r" % calls)
                check("25% of" in calls["seen"], "download progress in the row")
            check("downloads to" in await pg.inner_text("#wizard .wz-card"), "says downloads go to the network folder")
            await pg.screenshot(path=S + "model-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            # 6 · Privacy and updates
            await pg.wait_for_selector("text=Privacy and updates")
            check(await pg.locator("#wz-own button.on").get_attribute("data-v") == (s.get("own_net") or "chat"), "phoning home shows the saved mode")
            await pg.click("#wz-cert summary")
            await pg.fill("#wz-cert-pem", "not a certificate"); await pg.fill("#wz-key-pem", "not a key")
            await pg.click("[data-wz=cert]")
            await pg.wait_for_function("() => /PEM|match/.test(document.getElementById('toast').textContent)", timeout=5000)
            check(await pg.is_visible("#wz-cert-pem"), "the certificate form stays open after a bad upload")
            await pg.click("#wz-upd [data-v=install]")
            await pg.screenshot(path=S + "privacy-" + scheme + ".png")
            await pg.click("[data-wz=next]")
            await pg.wait_for_selector("text=Home lab is ready")
            s = await (await api("/api/settings")).json()
            check(s["github_auto_install"] is True, "check and install saved")
            check(s["own_net"] == "chat" or s.get("own_net") is None, "unchanged phoning home not rewritten")
            check("network folder" in await pg.inner_text(".wz-sum"), "the summary names the network folder")
            await pg.screenshot(path=S + "done-" + scheme + ".png")
            await advanced(pg, ctx, api, share, scheme)
            await pg.click("[data-wz=chat]")
            await pg.wait_for_function("() => document.getElementById('wizard').classList.contains('hidden')")
            check("#/chat" in pg.url, "Start a chat goes to Chat")
            # Finish later from the first step closes it and leaves settings alone
            await pg.goto(U + "/#/settings"); await pg.wait_for_timeout(800)
            await pg.evaluate("document.querySelector('#set-nav a[data-sec=maint]').click()")
            await pg.click("#wiz-again")
            await pg.wait_for_selector("#wizard .wz-card h1")
            await pg.click("[data-wz=later]")
            await pg.wait_for_function("() => document.getElementById('wizard').classList.contains('hidden')")
            # Advanced setup opens from Settings too, and Close leaves everything alone
            before = await (await api("/api/settings")).json()
            await pg.click("#wiz-adv")
            await pg.wait_for_selector("text=Power and memory")
            await pg.click("#wza-idle [data-v='0']")
            await pg.click("[data-wz=later]")
            check((await (await api("/api/settings")).json())["idle_unload"] == before["idle_unload"], "Close saved a change")
            # opened again, the first setup shows the folder that is in use; another choice stops downloads to it
            await pg.click("#wiz-again")
            await pg.click("[data-wz=skip]")
            await pg.wait_for_selector("#wz-nas .wz-wait.ok")
            await pg.click("input[name=wz-keep][value=nodes]")
            await pg.click("[data-wz=next]")
            await pg.wait_for_selector("text=Add your first node")
            sh = (await (await api("/api/model-shares")).json())["shares"]
            check(len(sh) == 1 and not sh[0]["downloads"], "On the nodes stops downloads to the network folder")
            await pg.click("[data-wz=later]")
            # put the rig back
            await ctx.request.delete(U + "/api/model-shares?id=" + sh[0]["id"])
            await ctx.request.delete(U + "/api/models/wiz-share-model")
            await ctx.request.post(U + "/api/backup/schedule", data=json.dumps({"enabled": False, "dir": ""}), headers={"content-type": "application/json"})
            await ctx.request.post(U + "/api/settings", data=json.dumps({"idle_unload": "", "wake_for_work": False, "chat_web_search": False, "chat_search_with": "", "notify": {"webhook_url": ""}}), headers={"content-type": "application/json"})
            await ctx.request.post(U + "/api/settings", data=json.dumps({"instance_name": "", "instance_accent": "", "github_auto_install": False, "keep_model_copies": True}), headers={"content-type": "application/json"})
            await ctx.close()
            print("ok", scheme)
        await b.close()
    shutil.rmtree(share, ignore_errors=True)
    print("PASS wizard")

asyncio.run(main())

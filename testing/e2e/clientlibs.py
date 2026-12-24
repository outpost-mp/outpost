# The official OpenAI, Anthropic and Ollama client libraries (Python and JavaScript) against the outside APIs.
# The checks are in clientlibs/clients.py and clients.mjs; this script installs the libraries, makes a token and runs both.
import http.cookiejar, json, os, shutil, ssl, subprocess, sys, time, urllib.request
E_ = os.path.abspath(os.environ.get("OUTPOST_E2E_DIR", ".")) + "/"
HERE = os.path.dirname(os.path.abspath(__file__)) + "/clientlibs/"
U = "https://127.0.0.1:18460"
# Newer versions: raise these, run the script, and read what it says.
PY = ["openai==3.76.1", "anthropic==2.25.0", "ollama==0.6.5"]
JS = ["openai@7.82.1", "@anthropic-ai/sdk@1.25.0", "ollama@0.6.4", "zod@4.6.7", "undici@8.14.1"]

pydir, jsdir = E_ + "clientlibs/py", E_ + "clientlibs/js"
os.makedirs(jsdir, exist_ok=True)
jobs = []
if not os.path.exists(pydir): jobs.append(subprocess.Popen([sys.executable, "-m", "pip", "install", "-q", "--target", pydir, *PY]))
if not os.path.exists(jsdir + "/node_modules"): jobs.append(subprocess.Popen(["npm", "install", "--silent", "--no-audit", "--no-fund", "--prefix", jsdir, *JS]))
assert all(j.wait() == 0 for j in jobs), "the libraries could not be installed (see above)"
shutil.copy(HERE + "clients.mjs", jsdir)  # imports are looked up next to the file

op = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl._create_unverified_context()), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
def call(path, body=None):
    return json.load(op.open(urllib.request.Request(U + path, json.dumps(body).encode() if body is not None else None, {"Content-Type": "application/json"})))
call("/api/login", {"password": open(E_ + "pw.txt").read().strip()})
token = call("/api/apitokens", {"name": "client libraries", "scope": "chat"})["token"]

crt = E_ + "ctl/tls.crt"  # the libraries check the certificate, as an app would
env = {**os.environ, "PYTHONPATH": pydir, "SSL_CERT_FILE": crt, "NODE_EXTRA_CA_CERTS": crt, "NO_PROXY": "127.0.0.1", "no_proxy": "127.0.0.1"}
node = call("/api/state")["nodes"][0]["id"]
def model(): return call("/api/state")["nodes"][0]["heartbeat"]["loaded_model"]
failed = 0
def until(what, ok):
    for _ in range(120):
        if ok(): return
        time.sleep(0.5)
    raise AssertionError("waited a minute for " + what)
# One after the other: the checks measure whether the one node is free again. With no model loaded, the first request
# also loads the model by name; the node then measures its speed, which would hold up the checks of quick errors.
for cmd in ([sys.executable, HERE + "clients.py"], ["node", jsdir + "/clients.mjs"]):
    call(f"/api/nodes/{node}/unload", {})
    until("the model to unload", lambda: not model())
    failed += subprocess.run([*cmd, U, token, "openai_plain"], env=env).returncode != 0
    assert model() == "tiny-test", "the request did not load the model it named"
    until("the speed check after the load", lambda: not call("/api/state")["nodes"][0].get("benching"))
    failed += subprocess.run([*cmd, U, token], env=env).returncode != 0
call(f"/api/nodes/{node}/load", {"name": "tiny-test", "ctx": 4096})  # as run.sh loaded it, for the scripts after this one
def ctx(): return [m.get("context_length") for m in json.load(op.open(urllib.request.Request(U + "/v1/models", headers={"Authorization": "Bearer " + token})))["data"] if m["id"] == "tiny-test"]
until("the model to be loaded again", lambda: ctx() == [4096])
assert not failed, "a library does not get what it expects from Outpost (FAIL lines above)"
print("CLIENTLIBS OK")

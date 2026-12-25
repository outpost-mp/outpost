# Stands in for Hugging Face in the rig: a picture sent to a chat makes the controller fetch a vision model, several GB
# for real. Every repository of the built-in catalog is "there", and each of its files is the rig's tiny test model.
# mock_claude.py serves it under /hf (OUTPOST_TEST_HF, set by run.sh).
import hashlib, json, os, re
from urllib.parse import unquote

HERE = os.path.dirname(os.path.abspath(__file__))
with open(HERE + "/fixtures/ctl-seed/models/tiny-test/tiny.gguf", "rb") as f:
    MODEL = f.read()
SHA = hashlib.sha256(MODEL).hexdigest()


def catalog():
    """repo -> file names, read from the catalog's Go source so a new entry needs nothing here."""
    with open(HERE + "/../../cmd/outpost/controller_models.go", encoding="utf-8") as f:
        src = f.read()
    repos = {}
    for entry in src.split("{ID: ")[1:]:
        repo = re.search(r'Repo: "([^"]+)"', entry)
        files = re.search(r'Files: \[\]string\{([^}]*)\}', entry)
        if repo and files:
            proj = re.search(r'MMProj: "([^"]+)"', entry)
            repos.setdefault(repo[1], set()).update(re.findall(r'"([^"]+)"', files[1]) + ([proj[1]] if proj else []))
    return repos


REPOS = catalog()


def answer(path):
    """(content type, body) for a path under /hf, or None when there is no such thing."""
    path = unquote(path.split("?")[0])[len("/hf/"):]
    tree = re.fullmatch(r"api/models/(.+)/tree/main", path)
    if tree:
        files = REPOS.get(tree[1])
        if files is None:
            return None
        return "application/json", json.dumps([{"type": "file", "path": f, "size": len(MODEL), "lfs": {"oid": SHA, "size": len(MODEL)}} for f in sorted(files)]).encode()
    repo, _, name = path.partition("/resolve/main/")
    if name in REPOS.get(repo, ()):
        return "application/octet-stream", MODEL
    return None

"""Helpers for the hidden checks of testing/task_grade (tasks/*.task, section "check"). Runs next to a finished project:

    python3 -I kit.py PROJECT_DIR CHECK_FILE      prints one line "GRADE {json}" at the end

Python standard library only: this file is sent to a node together with the project (tasks.py) and runs there in the
node's command sandbox. Each case is on its own: one that crashes or hangs is one failed case.
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile

ROOT = ""
CASES = []
LIMIT = 30  # seconds one command may take


def case(name):
    def deco(fn):
        CASES.append((name, fn))
        return fn
    return deco


def path(p):
    return os.path.join(ROOT, p)


def exists(p):
    return os.path.isfile(path(p))


def read(p):
    with open(path(p), encoding="utf-8", errors="replace") as f:
        return f.read()


def write(p, text):
    os.makedirs(os.path.dirname(path(p)) or ".", exist_ok=True)
    with open(path(p), "w", encoding="utf-8") as f:
        f.write(text)


def files():
    out = []
    for d, dirs, names in os.walk(ROOT):
        dirs[:] = [x for x in dirs if x not in (".git", "__pycache__", "node_modules", ".venv")]
        out += [os.path.relpath(os.path.join(d, n), ROOT).replace(os.sep, "/") for n in names]
    return sorted(out)


def run(*argv, stdin="", timeout=LIMIT, env=None, ok=True):
    """Runs a command in the project folder. Returns its stdout (ok=True: it must exit 0), or (code, stdout, stderr)."""
    r = subprocess.run(argv, cwd=ROOT, input=stdin, capture_output=True, text=True, timeout=timeout, env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1", **(env or {})})
    if not ok:
        return r.returncode, r.stdout, r.stderr
    assert r.returncode == 0, f"{' '.join(argv)[:80]} exited {r.returncode}: {(r.stderr or r.stdout).strip()[-300:]}"
    return r.stdout


def py(code, **kw):
    """Runs Python code with the project on its path; a failed assert in it fails the case."""
    return run(sys.executable, "-c", "import sys; sys.path.insert(0, '.')\n" + code, **kw)


def js(code, **kw):
    """Runs an ES module in the project folder (so it can import './x.js' or, through createRequire, CommonJS)."""
    name = "_grade_check.mjs"
    # Node prints a failed assert as a page of properties, of which only the end would be kept: say what came out instead.
    say = ("process.on('uncaughtException', e => { const j = v => { try { return JSON.stringify(v) ?? String(v); } catch { return String(v); } };\n"
           "  console.error(e?.code === 'ERR_ASSERTION' ? `got ${j(e.actual)?.slice(0, 130)}, want ${j(e.expected)?.slice(0, 130)}` : String(e?.stack || e).split('\\n').slice(0, 2).join(' ').slice(0, 290)); process.exit(1); });\n")
    write(name, say + "import assert from 'node:assert/strict';\nimport {createRequire} from 'node:module';\nconst require = createRequire(import.meta.url);\n"
                "const load = async p => { const m = await import(p); return {...(m.default && typeof m.default === 'object' ? m.default : {}), ...m}; };\n" + code)
    try:
        return run("node", name, **kw)
    finally:
        os.remove(path(name))


def gotest(code, d=".", name="zz_grade_test.go"):
    """Adds a Go test file to package directory d and runs only its tests (named TestGrade...)."""
    f = os.path.join(d, name)
    write(f, code)
    try:
        return run("go", "test", "-count=1", "-run", "TestGrade", "./" + d, timeout=180, env={"GOFLAGS": "-mod=mod", "GOTOOLCHAIN": "local", **_gocache()})
    finally:
        os.remove(path(f))


def _gocache():
    return {} if os.environ.get("HOME") and os.access(os.environ["HOME"], os.W_OK) else {"GOCACHE": os.path.join(tempfile.gettempdir(), "gocache")}


def gorun(*args, **kw):
    kw["env"] = {"GOTOOLCHAIN": "local", **_gocache(), **kw.get("env", {})}
    return run("go", "run", ".", *args, timeout=kw.pop("timeout", 180), **kw)


def fresh(fn):
    """A fresh copy of the project for a case that changes files; ROOT points at it while fn runs."""
    global ROOT
    old, tmp = ROOT, tempfile.mkdtemp(prefix="grade-")
    try:
        shutil.copytree(old, os.path.join(tmp, "p"))
        ROOT = os.path.join(tmp, "p")
        return fn()
    finally:
        ROOT = old
        shutil.rmtree(tmp, ignore_errors=True)


def grade(project, check_text):
    global ROOT
    ROOT = os.path.abspath(project)
    CASES.clear()
    try:
        exec(compile(check_text, "check", "exec"), {k: v for k, v in globals().items() if not k.startswith("__")})
    except Exception as e:  # a broken check is the set's fault, not the model's: say so
        return {"error": f"the check itself failed: {type(e).__name__}: {e}", "cases": []}
    out = []
    for name, fn in CASES:
        try:
            fresh(fn)
            out.append([name, True, ""])
        except Exception as e:
            lines = str(e).strip().splitlines() or [""]
            out.append([name, False, f"{type(e).__name__}: {' | '.join(lines[-4:])}"[:400]])
    return {"cases": out}


if __name__ == "__main__":
    with open(sys.argv[2], encoding="utf-8") as fh:
        print("GRADE " + json.dumps(grade(sys.argv[1], fh.read())))

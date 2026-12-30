"""Measures a check that Outpost does not have yet: is finished work what the person asked for? Used by testing/grade_tasks.py
(`run --request-check` and `request-check`); why, and what came out: docs/roadmap/check-against-the-request.md.

A model writes its tests from its plan, so a mistake in the plan passes them. Here a separate call to a local model sees only
the request (and the files the person sent with it), never the plan or the result, and writes a few examples of what must
happen. Each quotes the sentence it comes from; a second call drops those the person did not ask for. The rest are run
against the finished files.

This only measures. It works on the saved files of a finished task and changes nothing in Outpost. Because the set has a right
answer for each task, every example is run against that too: one that fails there is wrong, so its alarm is a false one.
The examples are model-written code: they run only as a job on a node, in its sandbox, as the hidden checks do.
"""
import json
import re
import time

import tasks as taskset

MOST = 6  # examples
WAIT = 1800  # seconds: for one answer, and for a cluster that has no room now
APART = ("js-slugify",)  # graded partly on something its request does not say, so it is left out of the totals

WRITE = """You check finished work for someone. You get their request, word for word, and the files they sent with it, but not the work itself. Write up to 6 small examples that show whether the work does what they asked.

Rules:
- Each example is about one thing the request states outright. Copy the sentence, or the part of it, that states it.
- Prefer what is easily got wrong: a limit, an edge value, two rules that meet, an error that must be raised. Use the request's own examples and numbers where it has them.
- Leave out everything the request leaves open: the wording of messages, an order or a format it does not give, a case it does not mention. If two sensible people could expect different results, do not write that example.
- Use only names, files, commands and formats that the request or the files they sent give.
- Work the expected result out from the request, step by step, before you write it down. Keep the inputs so small that no more than three numbers have to be added up; do not predict totals over the files they sent.
- An example runs alone in a fresh copy of the finished project's folder. The files they sent are there already, changed where the request asks for it: never write them out again. Make only a small file that is missing. Keep the code under 15 lines. It uses no network, no packages and nothing outside that folder.

Write only the examples, no other text. Each has this form, with your own text in place of what is in [brackets]:

<<<EXAMPLE LANGUAGE>>>
SAYS: [the words of the request, copied exactly, on one line]
SO: [these inputs give this result, worked out from those words; two sentences at most]
CODE:
[code for exactly these inputs, which loads or runs what the request names and calls expect with the result]
<<<END>>>

The language is LANGUAGE for all of them. The code of every example calls expect at least once. HELP"""

# One language for all examples of a task, chosen here (language): left to itself a model loads a Go package from Python.
HELP = {
    "python": """Each is a script. These helpers are there already, without an import: expect(got, want) compares. expect_error(SomeError, function, arguments...) wants that error. sh(program, argument, argument, stdin="", env={}) runs the very command the request gives, in whatever language the program is written, each word a string of its own, and returns an object with .code, .out and .err. Import all else you use, such as datetime. Import a library from the project's own modules, but never a program: what the request runs as a command is run with sh.""",
    "node": """Each is an ES module. These helpers are there already, without an import: expect(got, want) compares deeply. await expectError(() => ...) wants an error. sh(program, argument, argument, {stdin: "", env: {}}) runs the very command the request gives, each word a string of its own, and returns an object with .code, .out and .err. Load the project's modules with: const { name } = await load("./file.js");""",
    "go": """Each is one function func TestExample(t *testing.T) in the package of the project's root folder, with the imports it needs above it. This helper is there already: expect(t, got, want) compares.""",
}


AGREE = """Someone made a request. Another person wrote examples to check the finished work with. Some of the examples are wrong. Say for each whether the work must pass it.

For each example, first work out yourself, from the request alone, what must happen with exactly these inputs. Then compare that with what the example expects. Answer no when
- the example expects something else than the request says, also by one character or one unit,
- the request does not settle it: a careful person could do it differently and still have done all that was asked,
- it uses a name, a file, a command, an argument or a format that the request and its files do not give,
- its code is wrong, so it could fail on correct work.
An example may be in another language than the work it checks: a Python script that runs the work with sh is fine.

Write one line for each example, in this form, and nothing after the last one:
1: yes - why, in a few words
2: no - why, in a few words"""

BLOCK = re.compile(r"^<<<EXAMPLE\s+(\w+)>>>\s*\n(.*?)^<<<END>>>", re.M | re.S)
# "1: no - why", also as "- **1** - No."; but not "1. No error is raised", which is the model thinking aloud
VERDICT = re.compile(r"^[ \t>*#-]*(?:example[ \t]*)?(\d+)[ \t*:.)–—-]+(yes\b|no\b(?=[ \t*]*(?:$|[:.,;(–—-]|because|the |it )))[ \t*:.,;–—-]*(.*)$", re.M | re.I)

# Goes in front of the examples in the check that kit.py runs. An example fails when a comparison in it does not hold;
# anything else that goes wrong (a missing file, a crash, a mistake in the example) says less, and is counted apart, and so is
# an example that compared nothing.
HELPERS = r'''
import ast, re
PY = """import json, os, subprocess, sys
sys.path.insert(0, '.')
_ran = []
def _no(got, want):
    print('EXPECTED ' + repr(want)[:120].replace(chr(10), ' ') + ' GOT ' + repr(got)[:160].replace(chr(10), ' '), file=sys.stderr, flush=True)
    os._exit(3)
def _same(a, b):
    if isinstance(a, float) and isinstance(b, (int, float)):
        return a == b or abs(a - b) < 1e-9
    if isinstance(a, (list, tuple)) and type(a) is type(b):
        return len(a) == len(b) and all(map(_same, a, b))
    if isinstance(a, dict) and isinstance(b, dict):
        return a.keys() == b.keys() and all(_same(a[k], b[k]) for k in a)
    return a == b
def expect(got, want, *_):
    _ran.append(1)
    if not _same(got, want):
        _no(got, want)
def expect_error(kind, fn, *a, **kw):
    _ran.append(1)
    try:
        got = fn(*a, **kw)
    except kind:
        return
    except Exception as e:
        got = e
    _no(got, kind)
def sh(*argv, stdin='', env=None):
    argv = list(argv[0]) if len(argv) == 1 and isinstance(argv[0], (list, tuple)) else [str(a) for a in argv]
    r = subprocess.run(argv, input=stdin, capture_output=True, text=True, timeout=25, env={**os.environ, **(env or {})})
    r.code, r.out, r.err = r.returncode, r.stdout, r.stderr
    return r
subprocess.sh = sh
"""
JS = """import _assert from 'node:assert/strict';
import { createRequire } from 'node:module';
globalThis.require = createRequire(import.meta.url);
const _show = v => { try { return (JSON.stringify(v) ?? String(v)).slice(0, 140); } catch { return String(v); } };
const _no = (got, want) => { console.error('EXPECTED ' + _show(want) + ' GOT ' + _show(got)); process.exit(3); };
globalThis._ran = 0;
process.on('exit', c => { if (!c && !_ran) { console.error('nothing was compared'); process.exitCode = 4; } });
process.on('uncaughtException', e => { if (e?.code === 'ERR_ASSERTION') _no(e.actual, e.expected); console.error(e?.stack || String(e)); process.exit(1); });
globalThis.ExampleError = class extends Error { code = 'ERR_ASSERTION'; actual = 'something else'; get expected() { return this.message; } };
globalThis.expect = (got, want) => { _ran++; try { _assert.deepStrictEqual(got, want); } catch { _no(got, want); } };
globalThis.expectError = async fn => { _ran++; let got; try { got = await fn(); } catch { return; } _no(got, 'an error'); };
const { spawnSync: _spawn } = await import('node:child_process');
globalThis.sh = (...a) => {
  const o = typeof a.at(-1) === 'object' ? a.pop() : {};
  const r = _spawn(a[0], a.slice(1).map(String), {input: o.stdin ?? '', encoding: 'utf8', timeout: 25000, env: {...process.env, ...o.env}});
  if (r.error) throw r.error;
  return {code: r.status, out: r.stdout, err: r.stderr};
};
globalThis.load = async p => { const m = await import(p); return {...(m.default && typeof m.default === 'object' ? m.default : {}), ...m}; };
"""
GO = """import (
	"fmt"
	"reflect"
	"testing"
)
func expect(t *testing.T, got, want any) {
	t.Helper()
	g, w := reflect.ValueOf(got), reflect.ValueOf(want)
	list := func(v reflect.Value) bool { return v.Kind() == reflect.Slice || v.Kind() == reflect.Map }
	num := func(v reflect.Value) bool { return v.Kind() >= reflect.Int && v.Kind() <= reflect.Float64 }
	switch {
	case reflect.DeepEqual(got, want), list(g) && list(w) && g.Len()+w.Len() == 0:
	case (num(g) && num(w) || g.Kind() == w.Kind() && g.Kind() == reflect.String) && fmt.Sprint(got) == fmt.Sprint(want):
	default:
		t.Fatalf("EXPECTED %.120q GOT %.160q", fmt.Sprint(want), fmt.Sprint(got))
	}
}
"""

def example(lang, code):
    if lang == "python":
        code = re.sub(r"(?m)^(?:import (?:sh|expect|expect_error)|from \w+ import (?:sh|expect|expect_error)(?:, *(?:sh|expect|expect_error))*|from __future__ import .*)[ \t]*$", "", code)  # they are there already
        end = "\nif not _ran:\n    sys.exit('nothing was compared')\n"
        class Count(ast.NodeTransformer):  # an assert that is reached is a comparison
            def visit_Assert(self, n):
                return [ast.parse("_ran.append(1)").body[0], n]
        try:
            code = ast.unparse(Count().visit(ast.parse(code)))
        except SyntaxError:
            pass  # Python says so itself when it runs
        write("_example.py", PY + code + end)
        out = run(sys.executable, "_example.py", ok=False)
    elif lang == "node":
        write("_helpers.mjs", JS)  # a module of its own, so that an example may use the same names
        code = re.sub(r"(?m)^import \{[^}]*\b(?:expect|expectError|sh|load)\b[^}]*\} from ['\"][^.'\"].*$|^import \{ *(?:expect|expectError)(?: *, *(?:expect|expectError|sh|load))* *\} from .*$", "", code)
        code, own = re.subn(r"\bthrow new Error\(", "throw new ExampleError(", code)  # how some write a comparison
        write("_example.mjs", "import './_helpers.mjs';\n" + ("_ran = 1;\n" if own or re.search(r"\bassert\b", re.sub(r"(?m)(^|\s)//.*$", "", code)) else "") + code)
        out = run("node", "_example.mjs", ok=False)
    else:
        pkg = "main"
        for f in files():
            if "/" not in f and f.endswith(".go") and not f.endswith("_test.go"):
                pkg = (re.findall(r"^package (\w+)", read(f), re.M) or [pkg])[0]
        body = re.sub(r"(?m)^package \w+\s*$", "", code)
        write("zz_expect_test.go", "package " + pkg + "\n" + GO)
        write("zz_example_test.go", "package " + pkg + "\n" + body)
        env = {"GOFLAGS": "-mod=mod", "GOTOOLCHAIN": "local", **_go()}
        out = run("go", "test", "-count=1", "-v", "-run", "^(" + "|".join(re.findall(r"(?m)^func (Test\w+)", body) or ["TestExample"]) + ")$", ".", timeout=120, env=env, ok=False)
    said = [l.strip() for l in (out[1] + "\n" + out[2]).splitlines() if l.strip()]
    no = [l for l in said if re.search(r"(^|: )EXPECTED .* GOT ", l)]
    if out[0] != 0 and no:
        raise AssertionError("EXPECTED " + no[-1].split("EXPECTED ", 1)[1])
    if lang == "go" and out[0] == 0 and "--- PASS" not in out[1]:
        raise RuntimeError("nothing was compared")
    if lang == "go" and "--- FAIL" in out[1] and "panic:" not in out[1] + out[2]:
        why = [l for l in said if re.match(r"\w+_test\.go:\d+: ", l)][-1:] or ["the test to pass"]
        raise AssertionError("EXPECTED " + why[0][:200] + " GOT a failed test")
    if out[0] != 0 and lang == "python" and said and said[-1].startswith("AssertionError"):
        line = [l for l in said if l.startswith("assert ")][-1:] or ["the assert to hold"]
        raise AssertionError("EXPECTED " + line[0][:200] + " GOT " + said[-1][:90])
    if out[0] != 0:
        raise RuntimeError(" / ".join([l for l in said if re.match(r"[\w.\[\] ]*(Error|Exception)\b.*:", l)][-1:] or said[-3:])[-300:] or f"ended with code {out[0]}")

def _go():
    return {} if os.environ.get("HOME") and os.access(os.environ["HOME"], os.W_OK) else {"GOCACHE": os.path.join(tempfile.gettempdir(), "gocache")}
'''


def request_text(t):
    """All that the person said and sent."""
    out = "The request:\n" + t.prompt
    for f in t.followups:
        out += "\n\nWhen that was done, they asked for this as well (where it differs from the above, it holds):\n" + f
    if t.seed:
        out += "\n\nThe files they sent with it, as they were before the work:\n" + "".join(f"\n--- {k}\n{v}" for k, v in sorted(t.seed.items()))
    return out


def language(t):
    """What the examples are written in: the language of a library, or python for a program that is run as a command. It goes
    by what the person said and sent, as Outpost would have to."""
    words = persons_words(t)
    if re.search(r"\bgo run\b", words):
        return "python"
    if re.search(r"\bGo (?:package|module|library)\b|\bin Go\b|\bGo code\b", words) or any(f.endswith(".go") for f in t.seed):
        return "go"
    if re.search(r"\bNode\b|\bJavaScript\b|\w\.m?js\b", words) or any(f.endswith((".js", ".mjs")) for f in t.seed):
        return "node"
    return "python"


def write_prompt(t):
    lang = language(t)
    more = " The work is a Go program: it cannot be imported. Run it with sh, with the command as the request writes it." if lang == "python" and "go run" in persons_words(t) else ""
    return WRITE.replace("LANGUAGE", lang).replace("HELP", HELP[lang] + more)


def persons_words(t):
    """What a quote may come from: what the person wrote, not the files."""
    return "\n".join([t.prompt, *t.followups])


def plain(s):
    """Text without the marks and spacing a model changes when it copies a sentence."""
    return re.sub(r"[\s`*_\"'“”‘’]+", " ", s).strip(" .,;:-").lower()


def parse(answer, words):
    """The examples in an answer: at most MOST, each with whether its quote is really in the request."""
    out = []
    for lang, body in BLOCK.findall(answer.replace("\r\n", "\n"))[:MOST]:
        m = re.match(r"\s*SAYS:\s*(.*?)\n\s*SO:\s*(.*?)\n\s*CODE:[ \t]*\n(.*)", body, re.S)
        if not m:
            continue
        lang = {"javascript": "node", "js": "node", "py": "python", "golang": "go"}.get(lang.lower(), lang.lower())
        code = re.sub(r"^```\w*\n|\n```\s*$", "", m[3].strip("\n"))
        parts = [plain(p) for p in re.split(r"\.\.\.|…", m[1]) if plain(p)]
        ex = {"lang": lang, "says": " ".join(m[1].split())[:300], "so": " ".join(m[2].split())[:300], "code": code + "\n"}
        ex["quoted"] = bool(parts) and all(len(p) >= 8 and p in plain(words) for p in parts)
        if lang in ("python", "node", "go") and re.search(r"expect|assert|throw new Error|\bt\.(?:Error|Fatal)", code):
            out.append(ex)
    return out


def check_text(examples):
    """The examples as a check for kit.py: one case each, named by its number."""
    return HELPERS + "".join(f"\n@case({str(i)!r})\ndef _():\n    example({e['lang']!r}, {e['code']!r})\n" for i, e in enumerate(examples))


def outcome(case):
    _, ok, why = case
    return ("passed", "") if ok else ("failed" if why.startswith("AssertionError: EXPECTED ") else "error", why.split(": ", 1)[-1][:300])


class Checker:
    """r: the Runner whose calls and nodes are used. model: the model that writes and agrees; "" takes the one on the node that
    planned the task, else any that is loaded."""

    def __init__(self, r, model="", think=True):
        self.r, self.model, self.think, self.first = r, model, think, ""

    def loaded(self):
        """A chat model that a node has loaded: naming another would make Outpost load it in the place of what runs now. All of
        them are the cluster's own, so no call here is ever paid for."""
        code, res = self.r.call(self.r.user, "GET", "/v1/models")
        have = [m["id"] for m in (res or {}).get("data") or [] if m.get("loaded") and m["id"] != "auto"] if code == 200 else []
        if self.model:
            have = [m for m in have if m == self.model]
        if not have:
            raise RuntimeError(f"no node has {self.model or 'a chat model'} loaded")
        return self.first if self.first in have else have[0]

    def ask(self, system, user):
        """One answer and the model that gave it, waiting for a free node as any other program does."""
        body = {"temperature": 0.2, "max_tokens": 12000 if self.think else 4000, "messages": [{"role": "system", "content": system}, {"role": "user", "content": user}]}
        if not self.think:
            body["reasoning_effort"] = "none"
        end = time.time() + WAIT
        while True:
            body["model"] = self.loaded()
            code, res = self.r.user.call("POST", "/v1/chat/completions", body, WAIT)
            if code == 200 and res and res.get("choices"):
                return res["choices"][0]["message"].get("content") or "", body["model"]
            if code not in (0, 429, 502, 503, 504) or time.time() > end:
                raise RuntimeError(f"the model gave no answer ({code}): {str(res)[:200]}")
            time.sleep(20)

    def check(self, t, project_zip, planner=""):
        """The record of one finished task; planner is the id of the node that planned it. Never raises: what went wrong is in it."""
        rec = {"task": t.id, "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "think": self.think}
        try:
            ns = self.r.fresh_nodes()
            self.first = (ns.get(planner) or {}).get("model", "")
            cases = self.r.grade(t, project_zip, ns)
            if not cases:
                raise RuntimeError("the hidden checks gave no result")
            rec["right"] = all(c[1] for c in cases)
            rec["grade"] = [sum(1 for c in cases if c[1]), len(cases)]
            t0, said = time.time(), request_text(t)
            answer, rec["model"] = self.ask(write_prompt(t), said)
            exs = parse(answer, persons_words(t))
            rec["minutes"], rec["examples"] = [round((time.time() - t0) / 60, 1), 0, 0], exs
            if not exs:
                rec["answer"] = answer[-1500:]
                return rec
            t1 = time.time()
            shown = "\n\n".join(f"Example {i + 1} ({e['lang']}), from \"{e['says']}\": {e['so']}\n{e['code']}" for i, e in enumerate(exs))
            verdicts = self.ask(AGREE, said + "\n\nThe examples. Each runs in the folder of the finished project. Helpers that are there without an import: expect(got, want) compares; expect_error wants an error; sh(...) runs a program and gives .code, .out and .err; load(...) loads a JavaScript module.\n\n" + shown)[0]
            for n, yes, why in VERDICT.findall(verdicts.replace("\r\n", "\n")):
                if 1 <= int(n) <= len(exs):
                    exs[int(n) - 1].update(agreed=yes.lower() == "yes", why=why.strip()[:200])
            if not any("agreed" in e for e in exs):  # no answer is not a no: it would look as if the call dropped them all
                raise RuntimeError("the second call gave no verdict: " + verdicts[-150:])
            t2 = time.time()
            check = check_text(exs)
            for c in self.r.grade(t, project_zip, ns, check):
                exs[int(c[0])]["result"], exs[int(c[0])]["said"] = outcome(c)
            t3 = time.time()
            for c in self.r.grade(t, taskset.zip_files(t.reference()), ns, check):  # not part of the check: it judges the check
                exs[int(c[0])]["on_right"], exs[int(c[0])]["on_right_said"] = outcome(c)
            rec["minutes"] = [round(s / 60, 1) for s in (t1 - t0, t2 - t1, t3 - t2)]
        except Exception as e:
            rec["error"] = f"{type(e).__name__}: {e}"[:300]
        return rec


def kept(e, second=True):
    """Does the example count? second=False: as if there were no second call."""
    return bool(e.get("quoted")) and (bool(e.get("agreed")) or not second)


def alarms(rec, second=True, errors=False):
    """The examples that say the work is wrong."""
    bad = ("failed", "error") if errors else ("failed",)
    return [e for e in rec["examples"] if kept(e, second) and e.get("result") in bad]


def line(rec):
    if "error" in rec:
        return f"{rec['task']}: not measured: {rec['error']}"
    ex = rec["examples"]
    use = [e for e in ex if kept(e)]
    n = lambda what: sum(1 for e in use if e.get("result") == what)
    failed = alarms(rec)
    true = sum(1 for e in failed if e.get("on_right") == "passed")
    return (f"{rec['task']}: {'right' if rec['right'] else 'wrong'} ({rec['grade'][0]}/{rec['grade'][1]}); {len(ex)} examples, {sum(1 for e in ex if not e['quoted'])} with a made-up quote, "
            f"{sum(1 for e in ex if e['quoted'] and not e.get('agreed'))} dropped by the second call, {n('passed')} passed, {len(failed)} failed"
            + (f" ({true} of them right)" if failed else "") + f", {n('error')} did not run; {sum(rec['minutes']):.1f} min more")


def summary(recs):
    """What decides whether the check is worth building in: false alarms on right results against wrong results caught."""
    ok = [r for r in recs if "error" not in r and r["task"] not in APART]
    if not ok:
        return ["nothing was measured"]
    right, wrong = [r for r in ok if r["right"]], [r for r in ok if not r["right"]]
    out = [f"{len(ok)} results, {len(right)} right and {len(wrong)} wrong; {sum(sum(r['minutes']) for r in ok) / len(ok):.1f} minutes more a task; {sum(1 for r in ok if not r['examples'])} without a usable example"]
    for name, second, errors in (("the check", True, False), ("if examples that did not run count too", True, True), ("without the second call", False, False)):
        hit = [r for r in wrong if alarms(r, second, errors)]
        true = [r for r in hit if any(e.get("on_right") == "passed" for e in alarms(r, second, errors))]
        out.append(f"{name}: flags {sum(1 for r in right if alarms(r, second, errors))} of {len(right)} right results; catches {len(hit)} of {len(wrong)} wrong ones, {len(true)} of them for a right reason")
    ex = [e for r in ok for e in r["examples"]]
    use = [e for e in ex if kept(e)]
    out.append(f"examples: {len(ex)} written, {len(use)} used, {sum(1 for e in use if e.get('on_right') != 'passed')} of those do not pass on the known right answer; "
               f"of the {len(ex) - len(use)} dropped, {sum(1 for e in ex if not kept(e) and e.get('on_right') == 'passed')} were fine")
    apart = [r for r in recs if r["task"] in APART]
    if apart:
        out.append("not in these figures (graded on more than its request says): " + "; ".join(line(r) for r in apart))
    return out

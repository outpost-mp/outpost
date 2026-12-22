"""Tier prompts: score the built-in prompts on every chat model the cluster has loaded (testing/prompt_eval.py).

Read-only (model calls that store nothing), but each model takes 30 to 60 minutes, so the tier is hand-started:
OUTPOST_LAB_TIERS=prompts OUTPOST_LAB_ROWS=prompt-quality-checks. A check fails when a score falls more than 5 points
(two cases in the small sets) below testing/prompts/baseline.json for that model; a model with no baseline passes with a note. Every score is written
to OUTPOST_LAB_PROMPT_SCORES (default prompt-scores.json) as it comes in, so a run's scores can be kept with
`python3 testing/prompt_eval.py --save-baseline --from prompt-scores.json`. OUTPOST_LAB_PROMPT_MODELS (comma-separated
model ids) limits the run to those models, OUTPOST_LAB_PROMPT_CHECKS (tools, memory, review, worker, edit, planner) to those checks.
"""
import json
import os

import prompt_eval  # testing/ is on sys.path (lab_suite.py)
from . import check, Skip

_scores = {}


def _models(x):
    x.need_real_model()
    code, res = x.call("GET", "/v1/models")
    have = prompt_eval.chat_models(res) if code == 200 else []
    want = [m.strip() for m in os.environ.get("OUTPOST_LAB_PROMPT_MODELS", "").split(",") if m.strip()]
    models = [m for m in have if not want or m in want]
    if not models:
        raise Skip(f"none of {', '.join(want)} is loaded" if want else "no chat model is loaded")
    return models


def _probe(x, name):
    only = {c.strip() for c in os.environ.get("OUTPOST_LAB_PROMPT_CHECKS", "").split(",") if c.strip()}
    if only - set(prompt_eval.PROBES):
        raise AssertionError(f"unknown OUTPOST_LAB_PROMPT_CHECKS: {', '.join(sorted(only - set(prompt_eval.PROBES)))}")
    if only and name not in only:
        raise Skip("not in OUTPOST_LAB_PROMPT_CHECKS")
    timeout = int(os.environ.get("OUTPOST_LAB_TIMEOUT", "1200"))

    def chat(body):
        code, res = x.call("POST", "/v1/chat/completions", {**body, "seed": prompt_eval.SEED}, timeout=timeout)
        if code != 200 or not isinstance(res, dict):
            return {"error": f"HTTP {code}: {str(res)[:120]}"}
        return res

    drops, lost = [], []
    for model in _models(x):
        say = lambda s, m=model: x.lab.say("info", f"{m}: {s}")
        try:
            got = prompt_eval.PROBES[name](prompt_eval.steady(chat, say), model, say)
        except prompt_eval.NotScored as e:
            lost.append(f"{model}: {e}")
            continue
        x.lab.say("info", f"{model}: " + ", ".join(f"{k} {v}" for k, v in got.items()))
        entry = _scores.setdefault(model, {})
        entry.update(got)
        entry["_prompts"] = {**entry.get("_prompts", {}), **prompt_eval.prompt_hashes(name)}
        with open(os.environ.get("OUTPOST_LAB_PROMPT_SCORES", "prompt-scores.json"), "w") as f:
            json.dump(_scores, f, indent=1)
        d, notes = prompt_eval.compare(model, got, name)
        for n in notes:
            x.lab.say("info", n)
        drops += d
    bad = (["score dropped too far: " + "; ".join(drops)] if drops else []) + (
        ["not scored, the cluster lost the calls: " + "; ".join(lost)] if lost else [])
    if bad:
        raise AssertionError(" | ".join(bad))


@check("prompts.tools", "prompts")
def tools(x):
    _probe(x, "tools")


@check("prompts.memory", "prompts")
def memory(x):
    _probe(x, "memory")


@check("prompts.review", "prompts")
def review(x):
    _probe(x, "review")


@check("prompts.worker", "prompts")
def worker(x):
    _probe(x, "worker")


@check("prompts.edit", "prompts")
def edit(x):
    _probe(x, "edit")


@check("prompts.planner", "prompts")
def planner(x):
    _probe(x, "planner")

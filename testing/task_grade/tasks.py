"""Reads the task set (tasks/*.task) and packs a finished project for grading. The format is described in README.md."""
import base64
import io
import os
import re
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
SECTION = re.compile(r"^=== (prompt|followup|seed|solution|check)(?: (\S.*))?$", re.M)
KINDS = ("new", "vague", "fix", "change", "tests", "docs", "followup")
LEVELS = ("easy", "normal", "hard")


class Task:
    def __init__(self, tid, text):
        self.id, self.seed, self.solution, self.removed, self.followups = tid, {}, {}, [], []
        self.prompt = self.check = ""
        marks = list(SECTION.finditer(text))
        head = dict(l.split(": ", 1) for l in text[:marks[0].start()].splitlines() if l.strip())
        self.lang, self.kind, self.level = head["lang"], head["kind"], head["level"]
        self.needs = [n for n in head.get("needs", "").split(",") if n]
        assert self.kind in KINDS and self.level in LEVELS, f"{tid}: unknown kind or level"
        for i, m in enumerate(marks):
            body = text[m.end() + 1:marks[i + 1].start() if i + 1 < len(marks) else len(text)]
            what, name = m[1], m[2]
            if what == "seed":
                self.seed[name] = body
            elif what == "solution":
                if name.startswith("-"):
                    self.removed.append(name[1:])
                else:
                    self.solution[name] = body
            elif what == "followup":
                self.followups.append(body.strip())
            else:
                setattr(self, what, body.strip() + ("\n" if what == "check" else ""))
        assert self.prompt and self.check and self.solution, f"{tid}: prompt, solution and check are needed"

    def reference(self):
        """The files of a right answer."""
        return {k: v for k, v in {**self.seed, **self.solution}.items() if k not in self.removed}


def load(only=()):
    d = os.path.join(HERE, "tasks")
    out = []
    for f in sorted(os.listdir(d)):
        if f.endswith(".task") and (not only or f[:-5] in only):
            with open(os.path.join(d, f), encoding="utf-8") as fh:
                out.append(Task(f[:-5], fh.read()))
    gone = set(only) - {t.id for t in out}
    if gone:
        raise SystemExit(f"no such task: {', '.join(sorted(gone))}")
    return out


def zip_files(files):
    b = io.BytesIO()
    with zipfile.ZipFile(b, "w", zipfile.ZIP_DEFLATED) as z:
        for name, text in sorted(files.items()):
            z.writestr(name, text)
    return b.getvalue()


def grade_script(project_zip, check):
    """One Python file that unpacks the project, the helpers and the check into its own folder and grades them. It is what
    a node runs (one input file, no other traffic); model-written code runs only there, inside the node's sandbox."""
    with open(os.path.join(HERE, "kit.py"), encoding="utf-8") as f:
        kit = f.read()
    return f'''import base64, io, os, subprocess, sys, zipfile
os.makedirs("g/p", exist_ok=True)
z = zipfile.ZipFile(io.BytesIO(base64.b64decode("{base64.b64encode(project_zip).decode()}")))
for i in z.infolist():
    if i.is_dir() or i.filename.startswith("/") or ".." in i.filename.split("/"):
        continue
    z.extract(i, "g/p")
for name, text in (("kit.py", {kit!r}), ("check.py", {check!r})):
    with open("g/" + name, "w", encoding="utf-8") as f:
        f.write(text)
sys.exit(subprocess.run([sys.executable, "-I", "g/kit.py", "g/p", "g/check.py"]).returncode)
'''

"""What lab_uipass.py may write into its report. The log and the uploaded report must not carry anything of the cluster's:
addresses, machine names, chat titles, ids or tokens. Stdlib only, tested by lab_unit_test.py."""
import html, os, re

# keys of the API's answers whose values are somebody's own words or machines
PRIVATE_KEYS = re.compile(r"(^|_)(name|title|label|host|hostname|url|address|addr|email|user|username|topic|repo|dir|path)$", re.I)
PATTERNS = [(re.compile(p, f), to) for p, to, f in [
    (r"\b([a-z]{1,10})_[0-9a-f]{8,}\b", r"\1_<id>", 0),
    (r"\b(https?|wss?|ssh|smb|nfs)://[^/\s\"']+", r"\1://<host>", re.I),
    (r"[\w.+-]+@[\w-]+(\.[\w-]+)+", "<email>", 0),
    (r"\b(?:[0-9a-f]{2}[:-]){5}[0-9a-f]{2}\b", "<mac>", re.I),
    (r"\b\d{1,3}(\.\d{1,3}){3}\b", "<ip>", 0),
    (r"(?<![\w:])(?=[0-9a-f:]*::|(?:[0-9a-f]{1,4}:){4})[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,7}(?![\w:])", "<ip>", re.I),
    (r"\b[\w-]+(\.[\w-]+)*\.(local|lan|home|internal|ts\.net)\b", "<host>", re.I),
    (r"(/home/|/Users/|\\Users\\)[^/\\\s\"']+", r"\1<user>", 0),
    (r"\b(?=[A-Za-z0-9_-]*\d)(?=[A-Za-z0-9_-]*[A-Za-z])[A-Za-z0-9_-]{24,}\b", "<token>", 0),
]]


def private_names(data, out=None):
    """Every name, title, host and the like in an API answer."""
    out = set() if out is None else out
    if isinstance(data, dict):
        for k, v in data.items():
            if isinstance(v, str) and PRIVATE_KEYS.search(k) and len(v.strip()) >= 3:
                out.add(v.strip())
            else:
                private_names(v, out)
    elif isinstance(data, list):
        for v in data:
            private_names(v, out)
    return out


def _norm(s):
    return re.sub(r"\d+", "0", " ".join(s.split())).lower()


class Scrub:
    def __init__(self, web_dir, names=()):
        src = []
        for f in sorted(os.listdir(web_dir)):
            if f.endswith((".js", ".html")):
                with open(os.path.join(web_dir, f), encoding="utf-8") as fh:
                    src.append(html.unescape(fh.read()))
        self.web = _norm(" ".join(src))
        names = sorted({n for n in names if len(n) >= 3}, key=len, reverse=True)
        self.names = re.compile(r"(?<!\w)(" + "|".join(map(re.escape, names)) + r")(?!\w)", re.I) if names else None

    def text(self, s):
        """Free text (an error, a path): addresses, ids, tokens and known names replaced."""
        for p, to in PATTERNS:
            s = p.sub(to, s)
        return self.names.sub("<name>", s) if self.names else s

    def page(self, s):
        """A page's address in the web UI (chat/<id>, settings@...): ours but for its ids."""
        return PATTERNS[0][0].sub(PATTERNS[0][1], s)

    def ours(self, s):
        """True when s is wording of the web UI itself: it is in web/, and is nobody's name."""
        if not s or self.text(s) != s:
            return False
        return re.search(r"(?<![a-z])" + re.escape(_norm(s)) + r"(?![a-z])", self.web) is not None

    def control(self, c):
        """A control's name for the report. Text the web UI does not hold is somebody's own and is left out."""
        for s in (c.get("text"), c.get("label")):
            if self.ours(s):
                return s
        parts = c.get("sig", "").split("|")
        what = c.get("id") or (parts[2] if len(parts) > 2 else "") or (parts[3] if len(parts) > 3 else "")
        return f"<{c.get('tag', 'control')}{' ' + self.text(what) if what else ''}>"

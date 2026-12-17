# office.py: write .docx, .xlsx and .pptx files with the Python standard library only (no python-docx,
# openpyxl or python-pptx needed). In run_code, a loaded office-documents skill puts this file in
# skills/office-documents/, so start the program with:
#     import sys; sys.path.insert(0, "skills/office-documents"); from office import *
# Text is escaped for you. Files open in Word, Excel, PowerPoint and LibreOffice.
import math, re, zipfile
from xml.sax.saxutils import escape as _esc

_BAD = re.compile("[\x00-\x08\x0b\x0c\x0e-\x1f\ufffe\uffff]")

def _x(s):
    return _esc(_BAD.sub("", str(s)), {'"': "&quot;"})

def _zip(path, parts):
    with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("[Content_Types].xml", parts.pop("[Content_Types].xml"))  # must come first
        for name, data in parts.items():
            z.writestr(name, data)

_RELS = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
         '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
         '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="%s"/>'
         '</Relationships>')

# ---------- Word ----------
def make_docx(path, blocks):
    """blocks: a list of (kind, value). kind is "title", "h1", "h2", "p", "bullet", "numbered" (value is text;
    **bold** inside text is made bold), "table" (value is a list of rows, the first row is the header) or
    "pagebreak" (value ignored)."""
    W = 'xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"'
    def runs(text, size=None, bold=False):
        out = []
        for i, part in enumerate(str(text).split("**")):
            if not part:
                continue
            rpr = ("<w:b/>" if bold or i % 2 else "") + ('<w:sz w:val="%d"/>' % size if size else "")
            inner = []
            for j, line in enumerate(part.split("\n")):  # a newline is a line break, a tab a tab stop
                if j:
                    inner.append("<w:br/>")
                for k, seg in enumerate(line.split("\t")):
                    if k:
                        inner.append("<w:tab/>")
                    if seg:
                        inner.append('<w:t xml:space="preserve">%s</w:t>' % _x(seg))
            out.append('<w:r>%s%s</w:r>' % ("<w:rPr>%s</w:rPr>" % rpr if rpr else "", "".join(inner)))
        return "".join(out)
    body, num = [], 0
    for kind, val in blocks:
        if kind != "numbered":
            num = 0
        if kind == "title":
            body.append('<w:p><w:pPr><w:spacing w:after="240"/></w:pPr>%s</w:p>' % runs(val, 44, True))
        elif kind in ("h1", "h2"):
            body.append('<w:p><w:pPr><w:keepNext/><w:spacing w:before="240" w:after="120"/></w:pPr>%s</w:p>' % runs(val, 32 if kind == "h1" else 26, True))
        elif kind == "bullet":
            body.append('<w:p><w:pPr><w:ind w:left="360" w:hanging="360"/></w:pPr>%s</w:p>' % runs("\u2022\t" + str(val)))
        elif kind == "numbered":
            num += 1
            body.append('<w:p><w:pPr><w:ind w:left="360" w:hanging="360"/></w:pPr>%s</w:p>' % runs("%d.\t%s" % (num, val)))
        elif kind == "pagebreak":
            body.append('<w:p><w:r><w:br w:type="page"/></w:r></w:p>')
        elif kind == "table":
            b = '<w:tblBorders>' + "".join('<w:%s w:val="single" w:sz="4" w:color="999999"/>' % e for e in ("top", "left", "bottom", "right", "insideH", "insideV")) + '</w:tblBorders>'
            val = [list(row) for row in (val or []) if row]
            if not val:
                continue
            ncol = max(len(row) for row in val)
            grid = "<w:tblGrid>%s</w:tblGrid>" % ('<w:gridCol w:w="%d"/>' % (9360 // ncol) * ncol)
            rows = []
            for r, row in enumerate(val):
                row = row + [""] * (ncol - len(row))
                cells = "".join('<w:tc><w:p>%s</w:p></w:tc>' % runs(c, None, r == 0) for c in row)
                rows.append("<w:tr>%s</w:tr>" % cells)
            body.append('<w:tbl><w:tblPr><w:tblW w:w="5000" w:type="pct"/>%s</w:tblPr>%s%s</w:tbl><w:p/>' % (b, grid, "".join(rows)))
        else:
            body.append("<w:p>%s</w:p>" % runs(val))
    doc = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:document %s><w:body>%s'
           '<w:sectPr><w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720" w:gutter="0"/></w:sectPr>'
           '</w:body></w:document>') % (W, "".join(body))
    _zip(path, {
        "[Content_Types].xml": '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
            '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>'
            '<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>',
        "_rels/.rels": _RELS % "word/document.xml",
        "word/document.xml": doc,
    })

# ---------- Excel ----------
def _col(n):
    s = ""
    while n:
        n, r = divmod(n - 1, 26)
        s = chr(65 + r) + s
    return s

# Functions newer than Excel 2010 must carry a prefix in the file, or Excel shows #NAME?.
_XLFN = {"XLOOKUP": "_xlfn.XLOOKUP", "XMATCH": "_xlfn.XMATCH", "IFS": "_xlfn.IFS", "SWITCH": "_xlfn.SWITCH",
         "MAXIFS": "_xlfn.MAXIFS", "MINIFS": "_xlfn.MINIFS", "TEXTJOIN": "_xlfn.TEXTJOIN", "CONCAT": "_xlfn.CONCAT",
         "LET": "_xlfn.LET", "UNIQUE": "_xlfn.UNIQUE", "SORT": "_xlfn._xlws.SORT", "FILTER": "_xlfn._xlws.FILTER",
         "SEQUENCE": "_xlfn.SEQUENCE", "SORTBY": "_xlfn.SORTBY"}
_FORMULA = re.compile(r"^=[A-Za-z_(+\-0-9$'\"]")

def _formula(f):
    # Function names outside "quoted text" get the prefix; one already written with it is left alone.
    parts = re.split(r'("(?:[^"]|"")*")', f)
    for i in range(0, len(parts), 2):
        parts[i] = re.sub(r"(?<![.\w])([A-Za-z][A-Za-z0-9.]*)\(",
                          lambda m: _XLFN.get(m.group(1).upper(), m.group(1)) + "(", parts[i])
    return "".join(parts)

def _sheet_names(names):
    out = []
    for n in names:
        n = re.sub(r"[\[\]:*?/\\]", "-", str(n)).strip().strip("'")[:31].strip().strip("'") or "Sheet"
        if n.lower() == "history":  # reserved by Excel
            n = "History-1"
        base, i = n, 2
        while n.lower() in (o.lower() for o in out):
            n = (base[:28] + "-%d" % i)
            i += 1
        out.append(n)
    return out or ["Sheet1"]

def make_xlsx(path, sheets):
    """sheets: {"Sheet name": rows}, rows a list of lists. A value is a number, text, or a formula as a string
    that starts with "=" and a letter, digit or bracket (for example "=SUM(B2:B9)"); write formulas in English
    with commas. The first row is made bold. Sheet names are cleaned up and cut to 31 characters."""
    sheets = dict(sheets) or {"Sheet1": []}
    keys = list(sheets)
    names = _sheet_names(keys)
    wb_sheets, wb_rels, ct, parts = [], [], [], {}
    for i, (key, name) in enumerate(zip(keys, names), 1):
        rows = []
        for r, row in enumerate(sheets[key], 1):
            cells = []
            for c, v in enumerate(row, 1):
                ref, st = "%s%d" % (_col(c), r), ' s="1"' if r == 1 else ""
                if v is None or v == "":
                    continue
                if isinstance(v, bool):
                    cells.append('<c r="%s" t="b"%s><v>%d</v></c>' % (ref, st, v))
                elif isinstance(v, (int, float)) and math.isfinite(v):
                    cells.append('<c r="%s"%s><v>%r</v></c>' % (ref, st, v))
                elif isinstance(v, str) and _FORMULA.match(v):
                    cells.append('<c r="%s"%s><f>%s</f></c>' % (ref, st, _x(_formula(v[1:]))))
                else:
                    cells.append('<c r="%s" t="inlineStr"%s><is><t xml:space="preserve">%s</t></is></c>' % (ref, st, _x(str(v)[:32767])))
            rows.append('<row r="%d">%s</row>' % (r, "".join(cells)))
        parts["xl/worksheets/sheet%d.xml" % i] = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
            '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>%s</sheetData></worksheet>' % "".join(rows))
        wb_sheets.append('<sheet name="%s" sheetId="%d" r:id="rId%d"/>' % (_x(name[:31]), i, i))
        wb_rels.append('<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>' % (i, i))
        ct.append('<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>' % i)
    n = len(names) + 1
    wb_rels.append('<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>' % n)
    parts.update({
        "[Content_Types].xml": '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
            '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>'
            '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>'
            '<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>' + "".join(ct) + '</Types>',
        "_rels/.rels": _RELS % "xl/workbook.xml",
        "xl/workbook.xml": '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" '
            'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>%s</sheets><calcPr calcId="0" fullCalcOnLoad="1"/></workbook>' % "".join(wb_sheets),
        "xl/_rels/workbook.xml.rels": '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">%s</Relationships>' % "".join(wb_rels),
        "xl/styles.xml": '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
            '<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>'
            '<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>'
            '<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>'
            '<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>'
            '<cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/></cellXfs>'
            '<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles></styleSheet>',
    })
    _zip(path, parts)

# ---------- PowerPoint ----------
_P = 'xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"'
_RT = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"

def _sp(i, name, x, y, w, h, paras):
    return ('<p:sp><p:nvSpPr><p:cNvPr id="%d" name="%s"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr>'
            '<p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr>'
            '<p:txBody><a:bodyPr wrap="square"><a:normAutofit/></a:bodyPr><a:lstStyle/>%s</p:txBody></p:sp>') % (i, name, x, y, w, h, paras)

def _para(text, size, bold=False, bullet=False):
    ppr = '<a:pPr marL="342900" indent="-342900"><a:buChar char="\u2022"/></a:pPr>' if bullet else ""
    return '<a:p>%s<a:r><a:rPr lang="en-US" sz="%d" b="%d" dirty="0"/><a:t>%s</a:t></a:r></a:p>' % (ppr, size, 1 if bold else 0, _x(text))

def make_pptx(path, slides):
    """slides: a list of {"title": text, "bullets": [text, ...], "notes": optional speaker notes (ignored)}.
    16:9 slides with a title and a bulleted text box; keep 3 to 6 short bullets per slide."""
    cx, cy = 12192000, 6858000
    theme = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Office">'
             '<a:themeElements><a:clrScheme name="Office"><a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1>'
             '<a:dk2><a:srgbClr val="1F497D"/></a:dk2><a:lt2><a:srgbClr val="EEECE1"/></a:lt2><a:accent1><a:srgbClr val="4F81BD"/></a:accent1><a:accent2><a:srgbClr val="C0504D"/></a:accent2>'
             '<a:accent3><a:srgbClr val="9BBB59"/></a:accent3><a:accent4><a:srgbClr val="8064A2"/></a:accent4><a:accent5><a:srgbClr val="4BACC6"/></a:accent5><a:accent6><a:srgbClr val="F79646"/></a:accent6>'
             '<a:hlink><a:srgbClr val="0000FF"/></a:hlink><a:folHlink><a:srgbClr val="800080"/></a:folHlink></a:clrScheme>'
             '<a:fontScheme name="Office"><a:majorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont><a:minorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme>'
             '<a:fmtScheme name="Office"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst>'
             '<a:lnStyleLst><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="25400"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="38100"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst>'
             '<a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst>'
             '<a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst></a:fmtScheme>'
             '</a:themeElements></a:theme>')
    tree = '<p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>%s</p:spTree></p:cSld>'
    master = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:sldMaster %s>' % _P + tree % "" +
              '<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>'
              '<p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst>'
              '<p:txStyles><p:titleStyle/><p:bodyStyle/><p:otherStyle/></p:txStyles></p:sldMaster>')
    layout = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:sldLayout %s type="blank" preserve="1">' % _P + tree % "" +
              '<p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>')
    rel = lambda items: ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">%s</Relationships>'
                         % "".join('<Relationship Id="%s" Type="%s%s" Target="%s"/>' % (i, _RT, t, g) for i, t, g in items))
    parts = {
        "_rels/.rels": _RELS % "ppt/presentation.xml",
        "ppt/slideMasters/slideMaster1.xml": master,
        "ppt/slideMasters/_rels/slideMaster1.xml.rels": rel([("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"), ("rId2", "theme", "../theme/theme1.xml")]),
        "ppt/slideLayouts/slideLayout1.xml": layout,
        "ppt/slideLayouts/_rels/slideLayout1.xml.rels": rel([("rId1", "slideMaster", "../slideMasters/slideMaster1.xml")]),
        "ppt/theme/theme1.xml": theme,
    }
    ids, prels, ct = [], [("rId1", "slideMaster", "slideMasters/slideMaster1.xml"), ("rId2", "theme", "theme/theme1.xml")], []
    for n, s in enumerate(slides, 1):
        shapes = _sp(2, "Title", 457200, 304800, cx - 914400, 1143000, _para(s.get("title", ""), 3600, True))
        bullets = "".join(_para(b, 2400, bullet=True) for b in s.get("bullets", [])) or "<a:p><a:endParaRPr lang=\"en-US\"/></a:p>"
        shapes += _sp(3, "Body", 457200, 1600200, cx - 914400, cy - 2057400, bullets)
        parts["ppt/slides/slide%d.xml" % n] = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:sld %s>' % _P + tree % shapes +
                                              '<p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>')
        parts["ppt/slides/_rels/slide%d.xml.rels" % n] = rel([("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml")])
        ids.append('<p:sldId id="%d" r:id="rId%d"/>' % (255 + n, n + 2))
        prels.append(("rId%d" % (n + 2), "slide", "slides/slide%d.xml" % n))
        ct.append('<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>' % n)
    parts["ppt/presentation.xml"] = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:presentation %s>' % _P +
        '<p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst>%s</p:sldIdLst>'
        '<p:sldSz cx="%d" cy="%d"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>' % ("".join(ids), cx, cy))
    parts["ppt/_rels/presentation.xml.rels"] = rel(prels)
    parts["[Content_Types].xml"] = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
        '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>'
        '<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>'
        '<Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>'
        '<Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>'
        '<Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>' + "".join(ct) + '</Types>')
    _zip(path, parts)

# Example:
# import os; os.makedirs("out", exist_ok=True)
# make_xlsx("out/x.xlsx", {"Data": [["Name", "Score"], ["Ann", 3], ["Bo", 5], ["Best", '=INDEX(A2:A3,MATCH(MAX(B2:B3),B2:B3,0))']]})
# make_docx("out/report.docx", [("title", "Q3 report"), ("h1", "Summary"), ("p", "Sales grew **12%**."), ("bullet", "North up"), ("table", [["Region", "Sales"], ["North", 120]])])
# make_xlsx("out/sales.xlsx", {"Sales": [["Region", "Sales"], ["North", 120], ["South", 95], ["Total", "=SUM(B2:B3)"]]})
# make_pptx("out/deck.pptx", [{"title": "Q3 results", "bullets": ["Sales up 12%", "Two new customers"]}])

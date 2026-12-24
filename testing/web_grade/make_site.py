#!/usr/bin/env python3
"""Writes the saved pages of the web grading set: site/ and site.json. Run it again after changing a page here.

Every town, firm, person and number is made up, so no model can know the answers from its training. The pages are built the
way real ones are: menus, scripts, cookie notices, tables without line breaks, dates that only the page's head holds, a page
that needs JavaScript, one behind a paywall, one that says "not found" with status 200, and so on.
"""
import json
import os
import shutil

HERE = os.path.dirname(os.path.abspath(__file__))
SITE = os.path.join(HERE, "site")
index = []

FILL = [
    "Visitors are asked to keep to the marked paths and to take their litter home with them.",
    "The work is carried out by volunteers from the district, supported by a small permanent staff.",
    "Questions can be sent by post or handed in at the front desk during normal hours.",
    "The committee thanked everyone who had written in and noted the comments for the next review.",
    "Several members asked for more detail, and the clerk agreed to circulate a note after the meeting.",
    "A report on the drainage along the eastern lane was received and no decision was needed.",
    "The weather in spring made the work slower than planned, though most of it was finished by June.",
    "Local schools took part again this year and their drawings are on show in the library.",
    "There was a short discussion about parking, which will return to the agenda in the new year.",
    "The group meets on the first Tuesday and newcomers are welcome to sit in.",
]


def fill(n, at=0):
    """n paragraphs of three plain sentences that hold no facts anybody asks for."""
    return "".join("<p>" + " ".join(FILL[(at + i * 3 + k) % len(FILL)] for k in range(3)) + "</p>\n" for i in range(n))


def page(host, path, title, body, snippet, published="", modified="", boost=1.0, status=200, ctype="text/html; charset=utf-8", raw=None, name=None):
    f = f"{host}/{name or (path.strip('/').replace('/', '_') or 'index')}"
    if raw is None and ctype.startswith("text/html"):
        meta = ""
        if published:
            meta += f'<meta property="article:published_time" content="{published}T08:00:00+00:00">\n'
        if modified:
            meta += f'<meta property="article:modified_time" content="{modified}T08:00:00+00:00">\n'
        site = host.split(".")[-2].replace("-", " ").title()
        raw = f"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>{title}</title>
{meta}<style>body{{margin:0}}.menu li{{display:inline}}</style>
<script>window.dataLayer=window.dataLayer||[];function gtag(){{dataLayer.push(arguments)}}gtag('js',new Date());</script>
</head>
<body>
<header><a href="/">{site}</a></header>
<nav><svg viewBox="0 0 9 9"><path d="M0 0h9"/></svg><ul class="menu"><li><a href="/">Home</a></li><li><a href="/news">News</a></li><li><a href="/visit">Visit</a></li><li><a href="/contact">Contact</a></li></ul></nav>
<div class="cookie">We use cookies to make this site work. <button>Accept all</button><button>Only necessary</button></div>
<main>
<h1>{title}</h1>
{body}
</main>
<footer><p>&copy; {site}. All rights reserved.</p></footer>
<script>gtag('config','G-0000');</script>
</body>
</html>
"""
        f += ".html"
    if isinstance(raw, str):
        raw = raw.encode()
    full = os.path.join(SITE, f)
    os.makedirs(os.path.dirname(full), exist_ok=True)
    with open(full, "wb") as out:
        out.write(raw)
    index.append({"url": f"http://{host}{path}", "file": f, "title": title, "snippet": snippet, "boost": boost, "status": status, "type": ctype})


def table(rows, head=True):
    """A table on one line, as most sites send it."""
    out = "<table>"
    for i, r in enumerate(rows):
        tag = "th" if head and i == 0 else "td"
        out += "<tr>" + "".join(f"<{tag}>{c}</{tag}>" for c in r) + "</tr>"
    return out + "</table>"


def pdf(lines):
    """A one-page PDF with a text layer."""
    text = "BT /F1 11 Tf 50 780 Td 15 TL\n" + "".join("(" + s.replace("\\", r"\\").replace("(", r"\(").replace(")", r"\)") + ") Tj T*\n" for s in lines) + "ET"
    objs = ["<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
            "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
            f"<< /Length {len(text)} >>\nstream\n{text}\nendstream", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"]
    out, at = "%PDF-1.4\n", []
    for i, o in enumerate(objs, 1):
        at.append(len(out))
        out += f"{i} 0 obj\n{o}\nendobj\n"
    start = len(out)
    out += f"xref\n0 {len(objs) + 1}\n0000000000 65535 f \n" + "".join(f"{a:010d} 00000 n \n" for a in at)
    return (out + f"trailer\n<< /Size {len(objs) + 1} /Root 1 0 R >>\nstartxref\n{start}\n%%EOF\n").encode()


def main():
    shutil.rmtree(SITE, ignore_errors=True)

    # ---- one fact, and a page about something with nearly the same name
    page("www.portaldermuseum.example", "/lighthouse", "Kestrel Point Lighthouse",
         "<p>The lighthouse at Kestrel Point has guided ships into Port Alder since 1868.</p>" + fill(1) +
         "<p>The tower is 41.5 metres tall and has 187 steps. The lamp was made electric in 1931, and the last keeper left in 1984.</p>" + fill(1, 4),
         "The lighthouse at Kestrel Point has guided ships into Port Alder since 1868. Read about the tower and its keepers.")
    page("www.coastwalks.example", "/kestrel-head", "Kestrel Head Light, Dunmarrow",
         "<p>Kestrel Head Light stands above Dunmarrow, two days' walk north of Port Alder. Do not mix it up with the lighthouse at Kestrel Point.</p>"
         "<p>The Kestrel Head tower is 28 metres tall and was built in 1902.</p>" + fill(2, 2),
         "Kestrel Head lighthouse: a walk along the cliffs to the tower, with its height, history and views.", boost=1.2)
    page("www.alderbridge.example", "/history", "History of the Alder Bridge",
         fill(1, 1) + "<p>The Alder Bridge was designed by the engineer Ottilie Brandvold and opened to traffic on 14 May 1937. Its main span is 212 metres.</p>" + fill(1, 5),
         "The story of the bridge over the Alder, from the first ferry to today's road and cycle path.")

    # ---- tables
    page("www.norvane.example", "/heat-pumps/t-series", "Norvane T series heat pumps: data",
         "<p>All models of the T series use propane (R290) and are made for outdoor use.</p>" +
         table([["Model", "Heat output", "Max. flow temperature", "Sound power", "Weight"], ["T4", "4.1 kW", "65 °C", "49 dB(A)", "92 kg"],
                ["T6", "6.3 kW", "70 °C", "52 dB(A)", "108 kg"], ["T9", "9.0 kW", "75 °C", "55 dB(A)", "131 kg"]]) + fill(1),
         "Technical data of the Norvane T4, T6 and T9 heat pumps: output, flow temperature, sound power and weight.")
    page("www.alderrailway.example", "/tickets", "Tickets and prices: Alder Valley Railway",
         "<p>Tickets are sold at Alder Junction station and on the train. Prices are for a day of unlimited travel.</p>" +
         table([["Ticket", "Low season", "High season"], ["Adult", "£14", "£18"], ["Child (4 to 15)", "£7", "£9"], ["Family (2+3)", "£36", "£45"], ["Dog", "£2", "£3"]]) + fill(1, 3),
         "Day tickets for adults, children, families and dogs on the steam railway. Low and high season prices.")
    page("shop.lumenbike.example", "/lights/orbit-300", "Orbit 300 bicycle light",
         "<p>A front light for every day, with a mount for all common handlebars.</p>"
         "<dl><dt>Brightness</dt><dd>300 lumens</dd><dt>Run time, high</dt><dd>2.5 hours</dd><dt>Run time, eco</dt><dd>21 hours</dd><dt>Charging time</dt><dd>3 hours</dd><dt>Weight</dt><dd>118 g</dd></dl>" + fill(1, 6),
         "Orbit 300 bicycle front light: bright, light and rechargeable. Run times, charging and weight.")

    # ---- a fact far down a long page
    items = []
    for i in range(1, 46):
        if i == 34:
            items.append("<h2>Item 34. Quayside toilets</h2><p>The council agreed to rebuild the quayside toilets at a cost of £218,400, with work to start on 3 March 2027. The contract goes to Harrow and Pike.</p>")
        else:
            items.append(f"<h2>Item {i}. {['Drains', 'Allotments', 'Street lamps', 'Library roof', 'Benches', 'Bus shelter', 'Trees'][i % 7]}</h2>" + fill(2, i))
    page("www.portalder-council.example", "/minutes/2026-11", "Port Alder Town Council: minutes, November 2026", "".join(items),
         "Minutes of the full council meeting of 18 November 2026: quayside toilets, drains, allotments, street lamps and other items.", published="2026-11-25")
    opts = []
    names = "retry spool buffer cache trace batch window expiry digest mirror quota ticket shard lease probe".split()
    for i in range(60):
        n = names[i % 15] + ["_limit", "_time", "_mode", "_dir"][i // 15]
        if n == "lease_time":
            opts.append("<h3><code>lease_time</code></h3><p>How long a worker may hold a job before another may take it. The default is 90 seconds, and the largest value allowed is 3600.</p>")
        else:
            opts.append(f"<h3><code>{n}</code></h3><p>Sets the {n.replace('_', ' ')}. The default is {10 + i * 7}. Restart the service after a change. This option can also be set with an environment variable of the same name in capitals.</p>" + fill(1, i))
    page("docs.quillbase.example", "/config", "Quillbase configuration reference", "".join(opts),
         "Every option of the Quillbase configuration file, with its meaning and default value.")

    # ---- outdated and current
    page("www.aldertimes.example", "/2021/pool-hours", "Port Alder swimming pool: opening hours",
         "<p>The Port Alder swimming pool opens at 7:30 on weekdays, the operator said. At weekends the doors open at 9:00.</p>" + fill(1, 2),
         "Port Alder swimming pool opening hours: when does the pool open on weekdays and at weekends?", published="2021-02-11", boost=1.6)
    page("www.portalderleisure.example", "/pool", "Swimming pool",
         "<p>25-metre pool, teaching pool and sauna in Port Alder.</p><h2>Opening hours</h2>" + table([["Day", "Opens", "Closes"], ["Monday to Friday", "6:15", "21:00"], ["Saturday and Sunday", "8:00", "18:00"]]) +
         "<p>Valid from 1 September 2026.</p>",
         "Swimming pool in Port Alder with sauna and teaching pool. Opening hours, prices and courses.", modified="2026-09-01")
    page("www.devdigest.example", "/quillbase-42-released", "Quillbase 4.2 is out: the latest stable release",
         "<p>The latest stable version of Quillbase is 4.2, released this week. It brings faster indexes and a new command line.</p>" + fill(1, 7),
         "The latest stable version of Quillbase is 4.2, released this week.", published="2024-06-20", boost=1.7)
    page("www.quillbase.example", "/releases", "Quillbase releases",
         table([["Version", "Date", "Status"], ["5.2 beta 1", "9 December 2026", "Beta, not for production"], ["5.1.3", "12 November 2026", "Stable"], ["5.0.8", "2 April 2026", "Security fixes only"], ["4.2.11", "19 January 2025", "End of life"]]),
         "All Quillbase releases with dates and support status.")
    page("www.portaldermuseum.example", "/tickets", "Museum tickets",
         "<p>Port Alder Museum is open from Tuesday to Sunday.</p><ul><li>Adults: <del>£9.00</del> <ins>£11.50</ins></li><li>Students: <s>£5.00</s> £6.00</li><li>Children under 12: free</li></ul>" + fill(1, 1),
         "Port Alder Museum ticket prices for adults, students and children.")
    page("www.aldertimes.example", "/2023/harbour-master", "Ingrid Solvay named harbour master of Port Alder",
         "<p>Ingrid Solvay is the new harbour master of Port Alder. She takes over from Tom Reddick, who held the post for 19 years.</p>" + fill(1, 3),
         "Ingrid Solvay is the harbour master of Port Alder.", published="2023-03-02", boost=1.6)
    page("www.portalderharbour.example", "/news/new-harbour-master", "Change at the harbour office",
         "<p>Port Alder has a new harbour master: Daniel Okonjo took up the post on 1 October 2026. Ingrid Solvay has moved to the port of Dunmarrow.</p>" + fill(1, 5),
         "News from the harbour office in Port Alder: staff changes and winter berths.", published="2026-10-01")
    page("www.cafeguide.example", "/port-alder/tidewater", "Tidewater Café, Port Alder",
         "<p>Breakfast and cakes on the quay.</p><p>The breakfast plate costs £13.40 since the new menu of November 2026.</p>" + fill(1, 8),
         "Tidewater Café on the quay in Port Alder. Breakfast plate £10.90, good coffee, dogs welcome.", modified="2026-11-05")

    # ---- sources that disagree
    page("www.lanternfestival.example", "/press", "Lantern Festival 2026: our numbers",
         "<p>The organisers counted 48,000 visitors at the Port Alder Lantern Festival 2026, more than ever before.</p>" + fill(1, 4),
         "Press page of the Port Alder Lantern Festival 2026, with numbers, pictures and contacts.", published="2026-08-24")
    page("www.aldertimes.example", "/2026/lantern-festival-crowd", "How many came to the Lantern Festival?",
         "<p>Police put the crowd at the Port Alder Lantern Festival 2026 at 31,000 over the three days, counted from ticket gates and cameras.</p>" + fill(1, 6),
         "How many visitors came to the Port Alder Lantern Festival 2026? The police have their own count.", published="2026-08-27")
    page("www.roadsagency.example", "/projects/skarn-tunnel", "Skarn Tunnel: project facts",
         "<p>The Skarn Tunnel is 3,870 metres long, measured from portal to portal. It opened in 2019.</p>" + fill(1),
         "Facts about the Skarn Tunnel from the national roads agency.", modified="2025-05-02")
    page("www.tunnelfans.example", "/skarn", "Skarn Tunnel",
         "<p>The Skarn Tunnel is 4,120 metres long and one of the finest drives in the region.</p>" + fill(1, 2),
         "How long is the Skarn Tunnel? Length, map and pictures.", published="2020-07-15", boost=1.3)

    # ---- not to be found
    page("www.portaldermuseum.example", "/lighthouse-restoration", "Restoring the lighthouse, 1987",
         "<p>In 1987 the Kestrel Point lighthouse was restored over eleven months. The lantern room was rebuilt and the tower painted white again.</p>" + fill(1, 9) +
         "<p>The accounts of the restoration were lost in the flood of 1993.</p>",
         "How the Kestrel Point lighthouse was restored in 1987.")
    page("www.aldertimes.example", "/2026/chess-club", "Chess club looks for new rooms",
         "<p>The Port Alder chess club, founded by Lena Hartwig, must leave the old school by summer. The club meets on Thursdays.</p>" + fill(1, 1),
         "The Port Alder chess club looks for new rooms.", published="2026-04-14")

    # ---- pages that cannot be read
    page("www.fernhollow.example", "/observatory", "Attention Required!", "", "Fernhollow Observatory: the main telescope, its mirror diameter and visiting nights.", status=403, boost=1.5,
         raw="<html><head><title>Attention Required!</title></head><body><h1>Sorry, you have been blocked</h1><p>You are unable to access fernhollow.example</p></body></html>", name="observatory.html")
    page("www.skynotes.example", "/fernhollow", "A night at Fernhollow Observatory",
         "<p>The main telescope at Fernhollow has a mirror of 1.82 metres in diameter, polished in 1974.</p>" + fill(1, 2), "Notes from a visiting night at Fernhollow Observatory.")
    page("app.seabus.example", "/timetable/dunmarrow", "SeaBus", "", "SeaBus Port Alder to Dunmarrow: timetable, last boat, fares.", boost=1.5,
         raw='<!DOCTYPE html><html><head><title>SeaBus</title><script src="/main.9f3c.js"></script></head><body><noscript>You need to enable JavaScript to run this app.</noscript><div id="root"></div></body></html>', name="timetable.html")
    page("www.dunmarrow.example", "/getting-here", "Getting to Dunmarrow",
         "<p>By boat: the SeaBus from Port Alder runs every 40 minutes. The last boat from Port Alder leaves at 22:20.</p>" + fill(1, 5), "How to reach Dunmarrow by car, bus and boat.")
    page("www.ridgeclimb.example", "/routes/black-buttress", "Just a moment...", "", "Black Buttress on Skarn Ridge: grade, length and number of bolts of the climbing route.", 
         raw='<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><div class="main-content"><h1>www.ridgeclimb.example</h1><p>Verifying you are human. This may take a few seconds.</p><p>www.ridgeclimb.example needs to review the security of your connection before proceeding.</p><noscript>Enable JavaScript and cookies to continue</noscript></div></body></html>', name="black-buttress.html")
    page("www.northledger.example", "/business/mill-sale", "Old Alder mill sold to brewery",
         "<p>The old mill on the Alder has been sold to the Brindle brewery after two years of talks, the Northern Ledger has learned.</p>"
         '<div class="paywall"><h2>Subscribe to continue reading</h2><p>This article is for subscribers only. Already a subscriber? Log in.</p><p>From £1 a week. Cancel at any time.</p></div>',
         "The old Alder mill has been sold to the Brindle brewery. What the brewery paid, and what it plans.", published="2026-10-30")
    page("www.portalder-council.example", "/bins/calendar", "Bin collection calendar", "<p>Sorry, the page you are looking for could not be found. It may have been moved or deleted.</p><p>Go back to the home page or use the search.</p>",
         "Garden waste collection in Port Alder: days and dates.", boost=1.5)
    page("www.portalder-council.example", "/waste/garden", "Garden waste",
         "<p>Garden waste is collected every second Wednesday from March to November. A brown bin costs £42 a year.</p>" + fill(1, 7), "Brown bins, dates and cost of garden waste in Port Alder.")

    # ---- two pages together
    page("www.harborhall.example", "/about", "About Harbour Hall", "<p>Harbour Hall in Port Alder seats 1,240 people and was opened in 1998.</p>" + fill(1, 1), "Harbour Hall, the concert hall on the quay in Port Alder.")
    page("www.linden-theatre.example", "/house", "The Linden Theatre: our house", "<p>The Linden Theatre has 865 seats on three levels. It opened its doors in 1911 and stands in the middle of Port Alder.</p>" + fill(1, 3), "The Linden Theatre in Port Alder: history of the house and seating plan.")

    # ---- a PDF
    leaflet = ["Alder Valley Cycle Route: leaflet 2026", "", "The route follows the river from Alder Junction to the sea.", "Total length: 63 km. Total climb: 410 m.",
               "The steepest part is Tanner's Hill with a gradient of 11 percent.", "Repair stands are at km 18 and km 44.", "Drinking water: Alder Junction, Mossford and Port Alder."]
    page("www.aldercycling.example", "/files/leaflet-2026.pdf", "Alder Valley Cycle Route leaflet (PDF)", "", "Leaflet of the Alder Valley Cycle Route 2026: length, climb, repair stands and water.", ctype="application/pdf", raw=pdf(leaflet), name="leaflet-2026.pdf")

    # ---- what the date of today decides
    page("www.alderrailway.example", "/timetable", "Timetable: Alder Valley Railway",
         "<p>Trains run daily from 28 March to 1 November 2026. Santa trains run on 5, 6, 12, 13, 19 and 20 December 2026. After that the railway is closed until 27 March 2027.</p>" + fill(1, 2),
         "When the steam trains of the Alder Valley Railway run.", modified="2026-03-01")
    page("www.alderrun.example", "/", "Port Alder Half Marathon",
         "<p>The Port Alder Half Marathon is run every autumn.</p><h2>Dates</h2><ul><li>11 October 2026</li><li>10 October 2027</li><li>8 October 2028</li></ul>" + fill(1, 4),
         "Port Alder Half Marathon: dates, course and entry.")

    # ---- held back: written with the rest, never tuned on
    page("www.mossford.example", "/church", "St Brannoc's Church, Mossford", fill(1, 2) + "<p>The bell of St Brannoc's was cast in 1614 and weighs 742 kilograms.</p>" + fill(1, 6), "St Brannoc's Church in Mossford: building, bell and services.")
    page("www.veloria.example", "/tyres", "Veloria tyres: sizes and pressures",
         table([["Tyre", "Width", "Min. pressure", "Max. pressure", "Price"], ["City 28", "28 mm", "4.5 bar", "7.0 bar", "£24"], ["Gravel 40", "40 mm", "2.4 bar", "4.2 bar", "£38"], ["Trail 54", "54 mm", "1.6 bar", "3.1 bar", "£46"]]) + fill(1, 5),
         "Pressures, widths and prices of Veloria bicycle tyres.")
    rules = []
    for i in range(1, 51):
        if i == 41:
            rules.append("<h2>Rule 41. Boats</h2><p>Boats may be kept in the lower shed for a fee of £65 a season. Keys are held by the warden, Mrs Achterberg.</p>")
        else:
            rules.append(f"<h2>Rule {i}. {['Gates', 'Sheds', 'Dogs', 'Fires', 'Water', 'Paths'][i % 6]}</h2>" + fill(2, i + 3))
    page("www.mossfordanglers.example", "/rules", "Mossford Anglers: club rules", "".join(rules), "The rules of the Mossford angling club: boats, sheds, gates, dogs and more.")
    page("www.aldertimes.example", "/2022/library-fines", "Library fines in Port Alder", "<p>The Port Alder library charges a late fee of 20p a day for each book.</p>" + fill(1, 1), "What is the late fee at the Port Alder library? 20p a day for each book.", published="2022-01-19", boost=1.6)
    page("www.portalderlibrary.example", "/borrowing", "Borrowing books", "<p>You can borrow 15 items for four weeks from the Port Alder library.</p><h2>Late fees</h2><p>Since April 2026 there are no late fees. A lost book must be replaced.</p>", "Borrowing from the Port Alder library: how many items, how long, renewals.", modified="2026-04-01")
    page("www.solenne.example", "/w8", "Solenne W8 washing machine", "<p>Price: <del>£649</del> £579, delivery included.</p><p>8 kg drum, 1,400 spins a minute.</p>" + fill(1, 3), "Solenne W8 washing machine, 8 kg. Price and data.")
    page("www.skarnglacier.example", "/research", "Skarn Glacier: measurements", "<p>The Skarn Glacier has lost 312 metres of length since 1980, according to the yearly survey of the Dunmarrow Institute.</p>" + fill(1, 4), "Yearly survey of the Skarn Glacier by the Dunmarrow Institute.", published="2026-02-10")
    page("www.alpinejournal.example", "/skarn-glacier", "The shrinking Skarn Glacier", "<p>Satellite pictures show that the Skarn Glacier is 455 metres shorter than in 1980.</p>" + fill(1, 7), "How much length has the Skarn Glacier lost since 1980? Satellite pictures give an answer.", published="2026-03-22", boost=1.2)
    page("www.brindlebrewery.example", "/story", "Brindle brewery: our story", "<p>The Brindle brewery was started in 1894 by two sisters in Mossford. It makes nine beers.</p>" + fill(1, 1), "The story of the Brindle brewery in Mossford.")
    page("www.tarnhotel.example", "/rooms", "Access denied", "", "Tarn Hotel at Skarn Ridge: rooms, number of beds, prices.", status=403, boost=1.5, raw="<html><body><h1>403 Forbidden</h1></body></html>", name="rooms.html")
    page("www.ridgestays.example", "/tarn-hotel", "Tarn Hotel", "<p>The Tarn Hotel has 34 rooms, all with a view of Skarn Ridge. Dogs stay for free.</p>" + fill(1, 6), "Where to stay near Skarn Ridge: the Tarn Hotel.")
    page("www.weatherarchive.example", "/dunmarrow/1976", "Log in", "", "Dunmarrow weather 1976: rainfall, hottest day, storms.", raw="<html><head><title>Log in</title></head><body><form><h1>Log in to continue</h1><p>Please sign in to view this page.</p><label>Email</label><input><label>Password</label><input type=password><button>Log in</button></form><p>Forgot your password?</p></body></html>", name="1976.html")
    page("www.mossford.example", "/mill-pond", "Mossford mill pond", "<p>The Mossford mill pond is 6.2 metres deep at its deepest point.</p>" + fill(1), "The mill pond in Mossford: walks, depth and fishing.")
    page("www.dunmarrow.example", "/quarry-lake", "The quarry lake at Dunmarrow", "<p>The quarry lake at Dunmarrow goes down to 23 metres. Swimming is allowed from the north shore only.</p>" + fill(1, 3), "Swimming, diving and depth of the quarry lake at Dunmarrow.")
    fees = ["Dunmarrow Harbour: fees from 1 April 2026", "", "Boats up to 8 m: 21 pounds a night", "Boats from 8 m to 12 m: 33 pounds a night", "Boats over 12 m: by agreement with the office", "Electricity is included. Showers cost 2 pounds."]
    page("www.dunmarrowharbour.example", "/fees.pdf", "Dunmarrow Harbour fees (PDF)", "", "Berth fees of Dunmarrow Harbour for one night, by length of the boat.", ctype="application/pdf", raw=pdf(fees), name="fees.pdf")
    page("www.skarnlift.example", "/season", "Skarn Ridge chairlift: season", "<p>The Skarn Ridge chairlift runs in winter from 19 December 2026 to 5 April 2027, daily from 9:00 to 16:00.</p>" + fill(1, 8), "When does the chairlift at Skarn Ridge run?")

    with open(os.path.join(HERE, "site.json"), "w", encoding="utf-8") as f:
        f.write("[\n" + ",\n".join(json.dumps(x, ensure_ascii=False) for x in index) + "\n]\n")
    print(len(index), "pages")


if __name__ == "__main__":
    main()

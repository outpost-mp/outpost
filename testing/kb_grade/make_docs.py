#!/usr/bin/env python3
"""Writes the documents of the graded set into docs/. They are committed, so this is needed only to change them.

    pip install python-docx openpyxl reportlab; python3 testing/kb_grade/make_docs.py

A made-up bicycle firm, so that no model can know the answers from its training. The files are the kinds people have:
an old and a new version of one handbook, two manuals that differ only in their numbers, tables long enough to be cut
into many passages, minutes that change an earlier decision, contracts, code. Change a fact here and its question in
questions.json together; TestStashGradeWords checks that every answer is in the document its question names.
"""
import csv
import io
import os
import random

import docx
import openpyxl
from reportlab.lib import colors
from reportlab.lib.pagesizes import A4
from reportlab.lib.styles import ParagraphStyle, getSampleStyleSheet
from reportlab.lib.units import mm
from reportlab.platypus import BaseDocTemplate, Frame, PageBreak, PageTemplate, Paragraph, SimpleDocTemplate, Spacer, Table, TableStyle

OUT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "docs")
R = random.Random(20251224)
SS = getSampleStyleSheet()
BODY = ParagraphStyle("b", parent=SS["BodyText"], fontSize=9.5, leading=12.5, spaceAfter=5)
H1, H2 = SS["Heading1"], SS["Heading2"]


def write(name, text):
    with open(os.path.join(OUT, name), "w", encoding="utf-8", newline="\n") as f:
        f.write(text.strip("\n") + "\n")


# ---- Word: the handbook, twice ----

def handbook(year, v):
    d = docx.Document()
    d.add_heading(f"Alderway Cycles Employee Handbook {year}", 0)
    d.add_paragraph(f"In force from 1 January {year}. This edition replaces all earlier ones. Questions go to the people team, people@alderway.example.")
    for title, paras in [
        ("1. Working hours", [
            f"The normal working week is {v['week']} hours, Monday to Friday. Core hours, when everybody is expected to be reachable, are {v['core']}. Outside core hours you arrange your day with your team lead.",
            "Workshop staff work in shifts. The early shift runs from 06:00 to 14:00 and the late shift from 14:00 to 22:00. Shift plans are published three weeks ahead, and swaps are agreed between colleagues and entered in the planning board.",
            "Overtime is agreed beforehand with the team lead. It is given back as time off within three months; it is paid out only when that is not possible, at 1.25 times the hourly rate."]),
        ("2. Time off", [
            f"Everybody has {v['leave']} days of paid leave a year, in addition to public holidays. Part-time staff receive leave in proportion to their hours, rounded up to the next half day.",
            f"Leave that is not used by 31 December carries over, up to {v['carry']} days, and lapses on {v['lapse']}. Requests of more than two weeks in a row need at least eight weeks' notice.",
            "After five complete years with the company you receive one additional day a year, up to a maximum of four additional days."]),
        ("3. Being ill", [
            "Call or message your team lead before the start of your shift, or by 09:30 if you work in the office. Do not send a colleague to say so for you.",
            f"A doctor's note is needed from day {v['note']} of an absence. Pay continues in full for the first six weeks; after that the statutory rules apply.",
            "If a child under twelve is ill and nobody else can look after them, you may stay at home for up to ten days a year with full pay."]),
        ("4. Parents", [
            f"Alongside the statutory rules, the company pays the second parent {v['parent']} weeks of full salary after a birth or an adoption. The weeks can be split into two blocks within the first year.",
            "Parents who come back may work reduced hours for up to three years and return to their earlier hours with three months' notice."]),
        ("5. Working from home", [
            f"Office staff may work from home up to {v['home']} days a week. Workshop and warehouse staff cannot, apart from training days.",
            "The company lends you a laptop, a screen and a headset. A one-off allowance of 250 euros helps with a desk or chair; keep the receipt and claim it within sixty days.",
            "Working from another country needs written consent from the people team beforehand, because of tax and social insurance, and is limited to twenty days a year."]),
        ("6. Travel and expenses", [
            f"Train travel is second class; first class is allowed for journeys over four hours. The daily allowance for meals is {v['meal']} euros inside the country and 45 euros abroad. Hotel rooms may cost up to {v['hotel']} euros a night, breakfast included.",
            "Private cars are repaid at 0.38 euros per kilometre. Claims are entered within thirty days of the trip, with receipts for everything above 10 euros. The finance team pays them with the next salary.",
            "Flights inside the country are not repaid unless the managing director has agreed to them in writing."]),
        ("7. Staff bikes and discounts", [
            f"After the trial period you may lease one Alderway bicycle at {v['lease']} euros a month, insurance included. Parts and accessories are sold to staff at 30 percent below the list price, for your own use only.",
            "Loan bikes in the courtyard are free for everybody for up to three days. Sign the book at reception."]),
        ("8. Training", [
            f"Each person has a training budget of {v['train']} euros a year. It covers course fees, exams and books. Unused budget does not carry over.",
            "If a course costs more than 2,000 euros, a repayment agreement is signed: whoever leaves within a year repays half of the fee."]),
        ("9. Safety", [
            "Safety shoes are worn everywhere behind the yellow line. Eye protection is needed at the truing stands, the grinder and the paint booth. The company replaces worn shoes once a year.",
            "Every accident, however small, goes into the accident book on the same day. The first-aid room is next to the tool store; the first aiders are named on the door.",
            "Lithium batteries that were dropped, are warm or have swollen go into the steel sand box in yard C, never into the workshop bin. Then call the battery line, extension 440."]),
        ("10. Leaving", [
            f"The trial period is {v['trial']} months, with two weeks' notice on either side. Afterwards the notice period is {v['notice']}, to the end of a month.",
            "On your last day you hand in keys, badge, laptop and any loan bike. The final payslip comes with the certificate of employment within four weeks."]),
        ("11. Raising a concern", [
            "If something is wrong and you do not want to raise it with your team lead, talk to the ombudsperson, Ines Okafor, extension 212. Messages can be left without a name in the grey box by the canteen.",
            "Nobody is put at a disadvantage for raising a concern in good faith."]),
    ]:
        d.add_heading(title, 1)
        for p in paras:
            d.add_paragraph(p)
    d.add_heading("Appendix: who to call", 1)
    t = d.add_table(rows=1, cols=3)
    for c, x in zip(t.rows[0].cells, ("Subject", "Person", "Extension")):
        c.text = x
    for row in (("Payroll", v["payroll"], "231"), ("IT help desk", "Tomasz Brandl", "300"), ("Building and keys", "Lena Marsh", "118"), ("Data protection", "Dr. Yusuf Adler", "270"), ("Battery line", "duty technician", "440")):
        for c, x in zip(t.add_row().cells, row):
            c.text = x
    d.save(os.path.join(OUT, f"employee-handbook-{year}.docx"))


# ---- Word: a contract and a policy ----

def contract():
    d = docx.Document()
    d.add_heading("Supply agreement: battery packs", 0)
    d.add_paragraph("between Alderway Cycles GmbH (the Buyer) and Novacell Energy s.r.o. (the Supplier), signed on 14 February 2025.")
    for h, ps in [
        ("1. Definitions", ["In this agreement “Pack” means the lithium-ion battery pack NC-540 with a nominal energy of 540 watt-hours, and “Working Day” means any day on which banks are open in both Prague and Bremen.", "“Forecast” means the Buyer's rolling estimate under clause 3; “Order” means a binding request under clause 4."]),
        ("2. Term", ["This agreement runs for three years from the date of signature. It then renews for one year at a time unless either party ends it in writing at least six months before the end of the current period."]),
        ("3. Forecast", ["On the first Working Day of each month the Buyer sends a Forecast for the next six months. The first two months of each Forecast are binding to 80 percent; the others are for planning only."]),
        ("4. Orders and delivery", ["The Supplier confirms each Order within three Working Days. Packs are delivered within eight weeks of confirmation, DAP Bremen.", "For each full week of delay the Buyer may deduct 1.5 percent of the value of the late Packs, up to 9 percent in all."]),
        ("5. Price", ["The price per Pack is 212 euros up to 2,000 Packs a year and 198 euros for every further Pack in that year. Prices are fixed until 31 December 2026. After that they may follow the lithium carbonate index, by no more than 6 percent a year.", "Invoices are due 45 days after delivery. For payment within ten days the Buyer may deduct 2 percent."]),
        ("6. Quality", ["Each Pack keeps at least 80 percent of its nominal energy after 700 full charge cycles. The Supplier tests every Pack and keeps the records for ten years.", "If more than 0.5 percent of the Packs in one delivery are faulty, the Buyer may send back the whole delivery at the Supplier's cost."]),
        ("7. Warranty", ["The Supplier's warranty is 30 months from delivery to the Buyer. Faulty Packs are replaced within 15 Working Days."]),
        ("8. Liability", ["Each party's liability is limited to 1.5 million euros a year. The limit does not apply to intent, gross negligence or injury to persons, nor to the cost of a recall under clause 9."]),
        ("9. Recall", ["If a safety fault in the Packs makes a recall necessary, the Supplier bears its cost up to 4 million euros. The party that learns of such a fault tells the other within 24 hours."]),
        ("10. Confidentiality", ["Both parties keep drawings, prices and test records secret during the agreement and for five years after it."]),
        ("11. Law", ["This agreement is governed by German law. Disputes are settled by arbitration in Hamburg, in English, by one arbitrator."])]:
        d.add_heading(h, 1)
        for p in ps:
            d.add_paragraph(p)
    d.save(os.path.join(OUT, "novacell-supply-agreement.docx"))


# ---- spreadsheets ----

BIKES = [("Crestline 400", 2890), ("Crestline 600", 3790), ("Marlow City", 1240), ("Marlow Cargo", 4350), ("Fenwick Junior 24", 640), ("Harrier Gravel", 2150)]
SHOPS = ["Velo Nord", "Radhaus Ems", "Pedal & Post", "Kettenwerk", "Bike Barn Leeds", "Cyclerie du Lac", "Zweirad Huber", "Tandem Tours", "Stadtrad Kiel", "Rad & Tat"]
CITY = dict(zip(SHOPS, ["Hamburg", "Lingen", "Dublin", "Leipzig", "Leeds", "Annecy", "Munich", "Ghent", "Kiel", "Graz"]))


def orders():
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Orders"
    ws.append(["Order no", "Date", "Customer", "City", "Model", "Qty", "Unit price EUR", "Status", "Ship date"])
    rows = []
    for i in range(240):
        shop = R.choice(SHOPS)
        model, price = R.choice(BIKES)
        day = 1 + i * 90 // 240
        month, dom = 7 + (day - 1) // 31, (day - 1) % 30 + 1
        status = R.choice(["shipped"] * 6 + ["paid"] * 2 + ["cancelled", "on hold"])
        qty = R.randint(1, 14)
        rows.append([f"AO-{25300 + i * 3}", f"2025-{month:02d}-{dom:02d}", shop, CITY[shop], model, qty, round(price * R.choice([0.62, 0.65, 0.68]), 2), status, f"2025-{month:02d}-{min(dom + R.randint(2, 9), 30):02d}" if status in ("shipped", "paid") else ""])
    rows[151] = ["AO-25753", "2025-08-26", "Kettenwerk", "Leipzig", "Marlow Cargo", 9, 2827.5, "on hold", ""]
    rows[63] = ["AO-25489", "2025-07-24", "Tandem Tours", "Ghent", "Harrier Gravel", 17, 1397.5, "shipped", "2025-07-29"]
    for r in rows:
        ws.append(r)
    ws = wb.create_sheet("Returns")
    ws.append(["Return no", "Order no", "Model", "Qty", "Reason", "Refund EUR"])
    for r in [["RT-118", "AO-25330", "Marlow City", 1, "frame scratched in transit", 806.0], ["RT-119", "AO-25402", "Crestline 400", 2, "display does not switch on", 3583.6],
              ["RT-120", "AO-25489", "Harrier Gravel", 3, "wrong frame size sent", 4192.5], ["RT-121", "AO-25561", "Fenwick Junior 24", 1, "customer changed their mind", 396.8], ["RT-122", "AO-25618", "Crestline 600", 1, "motor noise under load", 2463.5]]:
        ws.append(r)
    ws = wb.create_sheet("Targets")
    ws.append(["Model", "Target Q3 (bikes)", "Target Q4 (bikes)", "Account manager"])
    for r in [["Crestline 400", 260, 180, "Mirela Costa"], ["Crestline 600", 210, 240, "Mirela Costa"], ["Marlow City", 300, 120, "Jonas Feld"], ["Marlow Cargo", 150, 165, "Jonas Feld"], ["Fenwick Junior 24", 190, 410, "Ada Lindqvist"], ["Harrier Gravel", 230, 95, "Ada Lindqvist"]]:
        ws.append(r)
    wb.save(os.path.join(OUT, "orders-q3-2025.xlsx"))


def parts():
    kinds = [("Brake pad set", 9), ("Brake rotor 180 mm", 24), ("Chain 11-speed", 31), ("Cassette 11-42", 78), ("Derailleur hanger", 14), ("Inner tube 28 inch", 6), ("Tyre 45-622", 34), ("Spoke 284 mm", 1), ("Freehub body", 52), ("Bottom bracket", 41), ("Headset", 36),
             ("Handlebar grip pair", 17), ("Pedal pair", 29), ("Saddle", 48), ("Seat post 31.6 mm", 39), ("Kickstand", 22), ("Mudguard set", 33), ("Front light 80 lux", 64), ("Rear light", 27), ("Motor cover", 19), ("Speed sensor", 23), ("Torque sensor", 118), ("Display unit", 142), ("Charger 4 A", 96)]
    bins, out = list("ABCDEFGH"), []
    for i, (k, p) in enumerate(kinds):
        for j, (bike, _) in enumerate(BIKES):
            sku = f"{k.split()[0][:3].upper()}-{bike.split()[0][:2].upper()}{j}{100 + i * 7 + j}"
            out.append([sku, k, bike, f"{p * (1 + j * 0.07):.2f}", R.randint(0, 90), f"{R.choice(bins)}{R.randint(1, 40)}", R.choice(["Shimano Nordic", "Tektro Direct", "Kalder Parts", "Novacell Energy", "Ostrava Forge"])])
    with io.StringIO() as b:
        w = csv.writer(b, lineterminator="\n")
        w.writerow(["sku", "part", "fits_model", "list_price_eur", "stock", "bin", "supplier"])
        w.writerows(out)
        write("spare-parts.csv", b.getvalue())


# ---- PDF: manuals ----

TABLE = TableStyle([("GRID", (0, 0), (-1, -1), 0.4, colors.grey), ("BACKGROUND", (0, 0), (-1, 0), colors.lightgrey), ("FONTSIZE", (0, 0), (-1, -1), 8.5), ("VALIGN", (0, 0), (-1, -1), "TOP")])


def table(rows, widths):
    cell = ParagraphStyle("c", parent=BODY, fontSize=8.5, leading=10.5, spaceAfter=0)
    return Table([[Paragraph(str(c), cell) for c in r] for r in rows], colWidths=[w * mm for w in widths], style=TABLE, repeatRows=1)


JOBS = ["Front wheel", "Rear wheel", "Front brake caliper", "Rear brake caliper", "Brake rotor", "Stem", "Handlebar", "Seat post", "Saddle", "Crank arms", "Chainring", "Motor", "Torque sensor", "Speed sensor", "Battery rail", "Battery lock", "Display", "Wiring loom", "Front light", "Rear light", "Rear derailleur", "Shifter", "Chain", "Cassette", "Fork", "Headset", "Kickstand", "Rack", "Mudguards", "Main bearing"]
TOOLS = ["4 mm hex key", "5 mm hex key", "6 mm hex key", "8 mm hex key", "T25 key", "chain whip and cassette tool", "15 mm spanner", "bearing press"]
AREAS = ["assist level", "cut-off speed", "start-up torque", "display brightness", "light timer", "walk assist speed", "charge limit", "wheel circumference", "sensor smoothing", "idle time before switching off", "overheat warning", "brake light threshold", "shift pause", "battery reserve", "hill hold time"]
ERRORS = [("E-11", "Speed sensor gives no signal", "Magnet on the spoke has moved", "Set the magnet to {gap} mm from the sensor"), ("E-14", "Torque sensor out of range", "Bike was switched on with a foot on the pedal", "Switch off, take the load off the pedals, wait ten seconds and switch on"), ("E-21", "Motor too hot", "Long climb at the highest assist level", "Ride at a low assist level or let the motor cool below {cool} °C"),
          ("E-23", "Motor controller current fault", "Water in the motor plug", "Dry the plug, check phase resistance ({ohm} ohm between any two phases)"), ("E-31", "Battery communication lost", "Dirty contacts on the battery rail", "Clean the contacts with alcohol; replace the rail if pin {pin} is bent"), ("E-32", "Battery cell voltage uneven", "Battery stored empty", "Charge for {bal} hours without a break so that the cells even out"), ("E-37", "Battery too cold to charge", "Battery below 5 °C", "Bring the battery to room temperature first"),
          ("E-42", "Display does not match motor", "Part from the other model fitted", "Pair the display: hold + and light for {pair} seconds"), ("E-47", "Brake switch stuck", "Brake lever does not return", "Free the lever; replace the switch in the left lever"), ("E-55", "Memory fault in the controller", "Update was interrupted", "Load the firmware again over the service port at {baud} baud")]


def manual(model, v, seed):
    r = random.Random(seed)
    st = [Paragraph(f"{model} Service Manual", SS["Title"]), Paragraph(f"For workshops. Edition {v['ed']}. Applies to frame numbers from {v['frame']}.", BODY), Spacer(1, 8)]

    def sec(t):
        st.append(Paragraph(t, H1))

    def p(*xs):
        st.extend(Paragraph(x, BODY) for x in xs)
    sec("1 Safety")
    p("Take the battery out before any work on the motor, the wiring or the brakes. The capacitors in the motor controller hold a charge for some time: wait at least " + v["wait"] + " minutes after taking the battery out before you open the motor cover.",
      "Never clean the bicycle with a pressure washer. Water that gets past the motor seal is not covered by the warranty.",
      "Batteries are dangerous goods. A battery that is damaged is sent only in the steel box that the battery line provides.")
    sec("2 Technical data")
    st.append(table([["Item", "Value"], ["Motor", v["motor"]], ["Highest torque", v["torque"]], ["Battery", v["batt"]], ["Charging time from empty to full", v["charge"]], ["Weight without battery", v["kg"]], ["Permitted total weight", v["total"]], ["Tyre pressure front / rear", v["bar"]], ["Brake fluid", v["fluid"]]], [60, 90]))
    sec("3 Service intervals")
    p(f"The first service is due after {v['first']} km or three months, whichever comes first. After that the bicycle is serviced every {v['every']} km or once a year.",
      f"The motor bearing is greased every {v['grease']} km with lithium grease. The drive belt, where fitted, is replaced after {v['belt']} km. Brake fluid is changed every two years.")
    st.append(PageBreak())
    sec("4 Removing and fitting parts")
    n = 0
    for i, j in enumerate(JOBS):
        tool, nm, mins = r.choice(TOOLS), v["nm0"] + r.randint(0, 40), r.choice([5, 10, 15, 20, 30, 45, 60])
        st.append(Paragraph(f"4.{i + 1} {j}", H2))
        p(f"Working time: {mins} minutes. Tool: {tool}. Take the battery out first and secure the bicycle in the stand by the seat post, not by the top tube.",
          "Removing: mark the position before you loosen anything, so that it can go back in the same place. Loosen the bolts in turn, half a turn at a time, and keep washers in the order they came off. Look at the part and its seat for cracks, corrosion and wear; a part with cracks is never fitted again.",
          f"Fitting: clean the threads, put a drop of medium-strength thread lock on them and tighten to {nm} Nm. Check the tightening torque again after the first 50 km. "
          + r.choice(["The arrow on the part points in the direction of travel.", "The cable must not touch the frame edge.", "Do not grease the contact faces.", "The flat side of the washer faces outwards.", "A light film of grease keeps the part from creaking."]))
        n += 1
    st.append(PageBreak())
    sec("5 Settings in the service menu")
    p("Hold the + and − buttons together for five seconds to open the service menu. Each setting has a number. Changes take effect after switching off and on again.")
    rows = [["No.", "Setting", "Range", "Factory value", "Meaning"]]
    for i in range(90):
        a = AREAS[i % len(AREAS)]
        prof = ["Eco", "Tour", "Sport", "Rain", "Cargo", "Guest"][i // len(AREAS)]
        lo = r.randint(1, 20)
        hi = lo + r.randint(20, 200)
        rows.append([f"P{i + 101}", f"{prof} profile: {a}", f"{lo} to {hi}", str(r.randint(lo, hi)), f"Sets the {a} while the {prof} profile is chosen."])
    st.append(table(rows, [14, 52, 24, 22, 58]))
    st.append(PageBreak())
    sec("6 Error codes")
    p("The display shows the letter E and a number. Codes stay in memory until they are cleared in the service menu.")
    st.append(table([["Code", "Meaning", "Usual cause", "Remedy"]] + [[c, m, k, f.format(**v)] for c, m, k, f in ERRORS], [16, 44, 50, 60]))
    sec("7 Storage and transport")
    p(f"Store the battery at {v['store']} percent charge in a dry room between 10 and 20 °C, and check it every {v['check']} weeks. A battery that is stored empty can be damaged for good.",
      "For transport on a car rack take the battery and the display off. The rack must carry at least the weight of the bicycle.")

    def foot(c, d):
        c.setFont("Helvetica", 8)
        c.drawString(20 * mm, 10 * mm, f"{model} Service Manual, edition {v['ed']}")
        c.drawRightString(190 * mm, 10 * mm, str(d.page))
    SimpleDocTemplate(os.path.join(OUT, model.lower().replace(" ", "-") + "-service-manual.pdf"), pagesize=A4, title=f"{model} Service Manual", topMargin=18 * mm, bottomMargin=18 * mm, invariant=1).build(st, onFirstPage=foot, onLaterPages=foot)


def lease():
    st = [Paragraph("Commercial lease", SS["Title"]), Paragraph("Premises: Speicherstrasse 14, 28217 Bremen, ground floor and yard C. Landlord: Weserhof Immobilien KG. Tenant: Alderway Cycles GmbH.", BODY)]
    for h, ps in [
        ("§ 1 Premises", ["The Landlord lets to the Tenant 1,860 square metres of workshop and warehouse, 240 square metres of office and eighteen parking spaces in yard C."]),
        ("§ 2 Term", ["The lease begins on 1 April 2022 and ends on 31 March 2032. The Tenant may extend it twice, by five years each time, by written notice not later than twelve months before the end of the term."]),
        ("§ 3 Rent", ["The monthly rent is 17,400 euros plus value added tax, payable in advance by the third working day of each month.", "The rent follows the consumer price index. It is adjusted when the index has moved by more than 5 percent since the last adjustment, with effect from the month after the notice."]),
        ("§ 4 Running costs", ["In addition the Tenant pays an advance of 3,150 euros a month for heating, water, waste, cleaning of common areas and property tax. The Landlord settles the account within twelve months of the end of each calendar year."]),
        ("§ 5 Deposit", ["The Tenant provides a bank guarantee over three monthly rents. The Landlord returns it within six months of the end of the lease."]),
        ("§ 6 Use", ["The premises are used for building, repairing and storing bicycles. Batteries may be stored up to a total energy of 900 kilowatt-hours, in the fire-rated room only. Painting needs the consent of the building authority, which the Tenant obtains."]),
        ("§ 7 Repairs", ["The Tenant bears the cost of small repairs up to 400 euros each and 6,000 euros a year in all. Everything beyond that, and in every case the roof, the outer walls and the lift, is the Landlord's business.", "The Tenant has the roller doors and the lift serviced once a year and shows the Landlord the reports on request."]),
        ("§ 8 Alterations", ["Alterations to the building need written consent beforehand. At the end of the lease the Tenant removes them unless the parties agree otherwise. The crane rail in hall 2, installed in 2023, may stay."]),
        ("§ 9 Subletting", ["Subletting needs the Landlord's consent, which may be refused only for good cause. Parking spaces may be passed on to staff without consent."]),
        ("§ 10 Insurance", ["The Landlord insures the building against fire, storm and water. The Tenant insures its stock and keeps liability cover of at least five million euros."]),
        ("§ 11 Ending the lease early", ["Either party may end the lease without notice for good cause, in particular if the Tenant is behind with two monthly rents. The Tenant alone may end it on 31 March 2028, by notice given not later than 31 March 2027 and against payment of four monthly rents."])]:
        st.append(Paragraph(h, H2))
        st.extend(Paragraph(p, BODY) for p in ps)
    SimpleDocTemplate(os.path.join(OUT, "lease-speicherstrasse.pdf"), pagesize=A4, title="Commercial lease", invariant=1).build(st)


def newsletter():
    st = [Paragraph("Spokes: the Alderway newsletter, autumn 2025", H1)]
    for h, ps in [
        ("New paint line", ["Since September the frames are painted in our own booth. The line does 65 frames a day, against 40 at the old contractor, and the powder that misses the frame is caught and used again. Colour of the season is “heron grey”."]),
        ("Ride to the sea", ["Forty-three of us rode the 118 kilometres to Cuxhaven on 6 September, into the wind for most of the way. Hanne from the wheel team arrived first and had the fish rolls ready for everybody else. Next year's ride is planned for 5 September 2026."]),
        ("People", ["Welcome to Priya Raman, who took over the test laboratory in August from Otto Wendt. Otto retired after thirty-one years; he promises to come back for the summer party."]),
        ("Award for the Marlow Cargo", ["The Marlow Cargo won the “Family bike of the year” prize of the magazine Radwelt. The jury praised the low step and the brakes, and grumbled about the bell."]),
        ("From the canteen", ["From November the canteen opens at 06:30 so that the early shift gets a hot breakfast. A meal costs 4.20 euros; the soup is still 2 euros."]),
        ("Numbers", ["We built 11,460 bicycles in the first nine months, 8 percent more than last year. The Fenwick Junior grew most, by a third."])]:
        st.append(Paragraph(h, H2))
        st.extend(Paragraph(p, BODY) for p in ps)
    d = BaseDocTemplate(os.path.join(OUT, "newsletter-autumn-2025.pdf"), pagesize=(A4[0], 150 * mm), title="Spokes", invariant=1)
    d.addPageTemplates(PageTemplate(id="two", frames=[Frame(15 * mm, 12 * mm, 87 * mm, 126 * mm), Frame(108 * mm, 12 * mm, 87 * mm, 126 * mm)]))
    d.build(st)


# ---- notes, text and code ----

NOTES = {
    "minutes-2025-03-11.md": """# Product meeting, 11 March 2025

Present: Mirela, Jonas, Ada, Otto

## Crestline 700
- Launch planned for **1 October 2025**. Price target 4,490 euros.
- Motor: decision between Brevik and our own drive next time. Otto prefers Brevik because of the noise.
- Prototype count: six.

## Bell on the Marlow Cargo
- Customers find it too quiet. Jonas asks the supplier for a louder one.

## Next meeting
8 April, room Elbe.
""",
    "minutes-2025-04-08.md": """# Product meeting, 8 April 2025

Present: Mirela, Jonas, Otto. Excused: Ada

## Crestline 700
- Motor: we take the **Brevik D9**. Our own drive is too late for this model.
- Otto has two of the six prototypes on the test bench. One frame cracked at the bottom bracket after 61,000 load cycles; the target is 100,000.

## Fenwick Junior
- New colour "traffic light red" from June. The old yellow stays in the catalogue until it is sold out.

## Marlow Cargo bell
- Sample received. Still too quiet. Jonas tries another maker.
""",
    "minutes-2025-06-17.md": """# Product meeting, 17 June 2025

Present: Mirela, Jonas, Ada, Otto, Priya (guest)

## Crestline 700
- The frame gets a thicker shell at the bottom bracket. It adds 140 grams. New frames passed 112,000 load cycles.
- Because of the new frame the launch moves to **2 March 2026**. The October date is off.
- Price target now 4,690 euros, because of the frame and the motor.

## Test laboratory
- Priya takes over from Otto on 1 August.

## Bell
- Solved: brass bell from Kalder Parts, 1.90 euros each.
""",
    "minutes-2025-10-14.md": """# Product meeting, 14 October 2025

Present: Mirela, Jonas, Ada, Priya

## Crestline 700
- Pre-series of 40 bikes starts in week 48. Launch date from June stands.
- Dealers get the price list on 12 January.

## Returns
- Two Crestline 400 came back because the display did not switch on. Priya found a bad crimp in the display plug, batch 25-31. All bikes of that batch still in stock are checked before they leave.

## Marlow City
- Discontinued at the end of 2026. No successor for now. Spare parts for ten years.
""",
    "incident-2025-05-22-battery-fire.md": """# Incident report: battery fire in the charging room

Date: 22 May 2025, 21:40. Author: Lena Marsh. Status: closed

## What happened
A returned battery pack began to smoke on charging shelf 4. The late shift noticed the smell, the sprinkler came on at 21:44, and the fire brigade arrived at 21:52. Nobody was hurt. Eleven packs and the shelf were destroyed.

## Why
The pack had been dropped by a customer and was put on a normal charger because the return note did not say so. The cell damage was not visible from outside. The smoke detector above shelf 4 had been covered since the painting work in April, which cost about three minutes.

## Cost
Damage 38,700 euros. The insurance paid all but the excess of 5,000 euros.

## What we changed
1. Returned packs go to quarantine in yard C for 14 days and are never charged there.
2. The return form asks whether the pack was dropped or got wet.
3. Smoke detectors are checked every month; Lena signs the list.
4. Chargers in the charging room switch off at 22:00.
""",
    "network-runbook.md": """# Network runbook

Addresses here are examples from the documentation range.

## Overview
| Name | Role | Address |
| --- | --- | --- |
| heron | file server | 192.0.2.10 |
| curlew | backup server | 192.0.2.11 |
| plover | print server | 192.0.2.12 |
| dunlin | shop floor gateway | 192.0.2.20 |

## Backups
curlew pulls from heron every night at 01:15. Daily copies are kept for 30 days, monthly ones for 24 months. Once a quarter somebody restores one folder as a test and writes the result into the log.

## heron is full
1. Look at `/srv/share/_scans`: it grows fastest. Scans older than 90 days can go.
2. If that is not enough, extend the volume: `lvextend -L +200G /dev/vg0/share && resize2fs /dev/vg0/share`.
3. Tell the design team; their render cache is the next largest.

## Printer on the shop floor prints nothing
Restart the spooler on plover, not the printer: `systemctl restart cups`. If the queue is stuck, clear it with `cancel -a zebra-2`.

## Guest wifi
The password changes on the first Monday of each month. Reception has it on the card behind the desk. Guests get no access to the 192.0.2.0/24 network.

## Who may log in
Tomasz and Nadia have administrator accounts. Everybody else asks for access through the help desk; it is granted for eight hours at a time.
""",
    "customer-faq.txt": """Customer service: answers to common questions

Q: How far does a Crestline 400 go on one charge?
A: Between 60 and 110 kilometres. Cold weather, hills and the Sport profile shorten the range.

Q: Can I ride in the rain?
A: Yes. The motor and battery are protected against rain and spray, but not against a pressure washer or being under water.

Q: How long is the guarantee?
A: Two years on the whole bicycle, five years on the frame, and two years or 500 charge cycles on the battery, whichever comes first. The guarantee is tied to the frame number and passes to the next owner.

Q: I lost my battery key. What now?
A: Send us the number stamped on the lock and a photo of your proof of purchase. A new pair of keys costs 18 euros and takes about five working days.

Q: Can I return a bike I bought online?
A: Within 30 days, if it has been ridden less than 20 kilometres. We collect it; collection costs 49 euros. Bicycles built to order cannot be returned.

Q: Do you sell to the United States?
A: No. We ship within the European Union, Norway, Switzerland and the United Kingdom.

Q: Which child seat fits the Marlow City?
A: Any seat that clamps to a rack rated for 27 kilograms. Seats for the front are not allowed on this model.
""",
    "garden-club-notes.txt": """Garden club, odds and ends

Tomatoes: sow indoors at the end of February, plant out after the middle of May. The bed behind hall 2 gets sun from ten o'clock.
The rain barrel holds 300 litres. Close the tap in November or it cracks, as in 2022.
Compost is turned in March and September. No citrus, no cooked food.
The hedgehog house stays where it is.
Key to the shed: hook 7 in reception. Fee: 12 euros a year, paid to Hanne.
""",
    "battery_monitor.go": """// Package monitor watches the charging shelves and switches a shelf off when a pack gets too warm.
package monitor

import (
	"errors"
	"time"
)

const (
	warnTemp     = 45.0 // °C: a message to the duty technician
	cutTemp      = 58.0 // °C: the shelf loses power at once
	pollEvery    = 4 * time.Second
	maxMissed    = 3 // readings in a row that may fail before the shelf counts as lost
	coolDownTime = 25 * time.Minute
)

var errShelfLost = errors.New("shelf does not answer")

// Shelf is one charging shelf with up to twelve packs.
type Shelf struct {
	ID       int
	Packs    []Pack
	missed   int
	offUntil time.Time
}

// Pack is a battery pack on a shelf.
type Pack struct {
	Serial string
	Temp   float64
	Volts  float64
}

// Check reads one round of temperatures. It returns the serial number of the pack that caused a cut-off, or "".
func (s *Shelf) Check(read func(shelf int) ([]Pack, error), now time.Time) (string, error) {
	if now.Before(s.offUntil) {
		return "", nil // still cooling down
	}
	packs, err := read(s.ID)
	if err != nil {
		s.missed++
		if s.missed >= maxMissed {
			return "", errShelfLost
		}
		return "", nil
	}
	s.missed, s.Packs = 0, packs
	for _, p := range packs {
		if p.Temp >= cutTemp {
			s.offUntil = now.Add(coolDownTime)
			return p.Serial, nil
		}
	}
	return "", nil
}

// NeedsWarning lists the packs that are warm but not yet too warm.
func (s *Shelf) NeedsWarning() (out []string) {
	for _, p := range s.Packs {
		if p.Temp >= warnTemp && p.Temp < cutTemp {
			out = append(out, p.Serial)
		}
	}
	return out
}
""",
    "price_rules.py": '''"""Dealer prices. The web shop and the invoice program both import this module."""
from decimal import Decimal, ROUND_HALF_UP

BASE_DISCOUNT = Decimal("0.32")      # every dealer, off the list price
VOLUME_STEPS = [(50, Decimal("0.06")), (20, Decimal("0.03"))]  # bikes in one order, extra discount
FREE_SHIPPING_FROM = Decimal("7500")
SHIPPING_PER_BIKE = Decimal("38")


class PriceError(ValueError):
    pass


def dealer_price(list_price, quantity, *, new_dealer=False):
    """Price of one bike for a dealer who orders `quantity` of them.

    A dealer in the first year (new_dealer) gets no volume discount.
    """
    if quantity < 1:
        raise PriceError("quantity must be at least 1")
    discount = BASE_DISCOUNT
    if not new_dealer:
        for least, extra in VOLUME_STEPS:
            if quantity >= least:
                discount += extra
                break
    return (Decimal(list_price) * (1 - discount)).quantize(Decimal("0.01"), ROUND_HALF_UP)


def shipping(order_total, bikes, express=False):
    """Shipping for an order. Express doubles the price and is never free."""
    if express:
        return SHIPPING_PER_BIKE * 2 * bikes
    if order_total >= FREE_SHIPPING_FROM:
        return Decimal("0")
    return SHIPPING_PER_BIKE * bikes
''',
    "webshop-settings.yaml": """# Web shop, production
shop:
  name: Alderway online
  currency: EUR
  languages: [de, en, fr]
session:
  timeout_minutes: 45
  max_cart_items: 25
payments:
  provider: paylane
  methods: [card, invoice, sepa]
  invoice_limit_eur: 1500      # above this only card or sepa
  retry_after_seconds: 90
mail:
  from: shop@alderway.example
  order_copy_to: orders@alderway.example
stock:
  sync_every_minutes: 10
  reserve_minutes: 20          # a bike in the cart is held this long
maintenance:
  window: "Sunday 03:00-04:30"
  contact: Nadia Petrescu
""",
}


def main():
    os.makedirs(OUT, exist_ok=True)
    handbook(2023, dict(week=40, core="10:00 to 15:00", leave=26, carry=10, lapse="30 June", note=2, parent=2, home=1, meal=22, hotel=95, lease=49, train=600, trial="six", notice="four weeks", payroll="Otto Wendt"))
    handbook(2025, dict(week=38, core="10:00 to 14:30", leave=29, carry=5, lapse="31 March", note=4, parent=6, home=3, meal=28, hotel=120, lease=39, train=900, trial="four", notice="two months", payroll="Carla Nunes"))
    contract()
    orders()
    parts()
    manual("Crestline 400", dict(ed="4, May 2025", frame="C4-20000", wait="5", motor="Alderway A2 mid motor, 250 W", torque="65 Nm", batt="NC-540, 540 Wh, 36 V", charge="4 hours 20 minutes", kg="21.8 kg", total="140 kg", bar="3.5 bar / 4.0 bar", fluid="mineral oil", first=300, every="2,000", grease="6,000", belt="16,000", nm0=6, gap=8, cool=70, ohm="0.18", pin=3, bal=10, pair=8, baud="38,400", store=60, check=8), 4)
    manual("Crestline 600", dict(ed="2, July 2025", frame="C6-05000", wait="12", motor="Alderway A3 mid motor, 250 W", torque="85 Nm", batt="NC-720, 720 Wh, 48 V", charge="5 hours 45 minutes", kg="24.3 kg", total="160 kg", bar="3.0 bar / 3.3 bar", fluid="DOT 5.1", first=500, every="3,000", grease="9,000", belt="22,000", nm0=9, gap=5, cool=62, ohm="0.11", pin=6, bal=14, pair=12, baud="115,200", store=50, check=6), 6)
    lease()
    newsletter()
    for name, text in NOTES.items():
        write(name, text)


if __name__ == "__main__":
    main()

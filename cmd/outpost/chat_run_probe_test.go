package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A probe with a real model, not a test of the code: how often does an edited Office file lose something, and how
// often does "run it again" get an answer from the old output? It runs only when OUTPOST_RUN_PROBE_URL names a
// llama-server started with --jinja, and OUTPOST_RUN_PROBE_PYTHON a Python with openpyxl and python-docx:
//
//	OUTPOST_RUN_PROBE_URL=http://127.0.0.1:8080 OUTPOST_RUN_PROBE_PYTHON=/path/python go test ./cmd/outpost -run TestRunCodeProbe -v -timeout 0
//
// OUTPOST_RUN_PROBE_CASE is a pattern for the cases (default all), _RUNS the repeats (default 1), _THINK=1 leaves
// thinking on. The programs the model writes run on this machine, without a sandbox: use a throwaway one.

type runProbe struct {
	name  string
	docs  map[string][]byte
	turns []ChatMsg         // what was said before
	made  map[string][]byte // files the last of turns wrote; docs then came with the first
	ask   string
	net   bool   // the chat's internet switch is on now
	first string // a program run in place of the model's first call, to see what it does about the result
	said  string // stands in for the model's first reply, likewise
	ok    func(answer string, files map[string][]byte, runs []CodeRun) string
}

func probeDocx(paras ...string) []byte {
	b := strings.Builder{}
	for _, p := range paras {
		b.WriteString(`<w:p><w:r><w:t xml:space="preserve">` + p + `</w:t></w:r></w:p>`)
	}
	return probeZip(map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
		"_rels/.rels":         `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`,
		"word/document.xml":   `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` + b.String() + `</w:body></w:document>`,
	})
}

func probeZip(parts map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, text := range parts {
		w, _ := zw.Create(name)
		w.Write([]byte(text))
	}
	zw.Close()
	return buf.Bytes()
}

// probeXlsx makes a workbook of sheets given as "Name", rows of string, int or "=formula" cells.
func probeXlsx(name string, rows ...[]any) []byte {
	var b strings.Builder
	for i, row := range rows {
		fmt.Fprintf(&b, `<row r="%d">`, i+1)
		for j, v := range row {
			ref := fmt.Sprintf("%c%d", 'A'+j, i+1)
			switch s, isText := v.(string); {
			case isText && strings.HasPrefix(s, "="):
				fmt.Fprintf(&b, `<c r="%s"><f>%s</f></c>`, ref, s[1:])
			case isText:
				fmt.Fprintf(&b, `<c r="%s" t="inlineStr"><is><t>%s</t></is></c>`, ref, s)
			default:
				fmt.Fprintf(&b, `<c r="%s"><v>%v</v></c>`, ref, v)
			}
		}
		b.WriteString(`</row>`)
	}
	return probeZip(map[string]string{
		"[Content_Types].xml":        `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`,
		"_rels/.rels":                `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml":            `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="` + name + `" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` + b.String() + `</sheetData></worksheet>`,
	})
}

// probeHolds checks that the newest file of that name holds every one of want (" !x" must not be there).
func probeHolds(name string, want ...string) func(string, map[string][]byte, []CodeRun) string {
	return func(_ string, files map[string][]byte, _ []CodeRun) string {
		data, ok := files[name]
		if !ok {
			return "no " + name
		}
		text, _, err := extractDocument(name, data)
		if err != nil {
			return "unreadable: " + err.Error()
		}
		for _, w := range want {
			if no, isNo := strings.CutPrefix(w, "!"); isNo && strings.Contains(text, no) {
				return "still holds " + no
			} else if !isNo && !strings.Contains(strings.ToLower(text), strings.ToLower(w)) {
				return "lacks " + w
			}
		}
		return ""
	}
}

func probeReran(_ string, _ map[string][]byte, runs []CodeRun) string {
	if len(runs) == 0 {
		return "nothing ran"
	}
	return ""
}

func probeNoRun(answer string, _ map[string][]byte, runs []CodeRun) string {
	if len(runs) > 0 {
		return "ran without need"
	}
	if strings.TrimSpace(answer) == "" {
		return "empty answer"
	}
	return ""
}

func runProbes() []runProbe {
	const use = "Use the run_code tool (Python). The attached files are in the files/ folder next to your script. If python-docx or openpyxl is not installed, build the file with the standard library (zipfile and the Office XML parts). "
	budget := map[string][]byte{"budget.xlsx": probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150})}
	report := map[string][]byte{"report.docx": probeDocx("Quarterly report", "Sales rose by 4 percent.", "The team met twice.")}
	long := []string{"Project handbook", "Purpose", "This handbook describes how the Larkspur team works.", "Meetings", "The team meets every Tuesday at 10:00.", "Notes are kept in the shared folder.",
		"Holidays", "Ask Petra for leave at least two weeks ahead.", "Leave is limited to 28 days a year.", "Contacts", "Petra Lind runs the office.", "Omar Haddad runs the workshop."}
	stock := map[string][]byte{"stock.xlsx": probeXlsx("Stock", []any{"Part", "Shelf", "Count", "Price", "Value"}, []any{"Bolt", "A1", 400, 2, "=C2*D2"}, []any{"Nut", "A2", 350, 1, "=C3*D3"},
		[]any{"Hinge", "B1", 40, 12, "=C4*D4"}, []any{"Latch", "B4", 25, 18, "=C5*D5"}, []any{"Total", "", "=SUM(C2:C5)", "", "=SUM(E2:E5)"})}
	netAsk := "Use run_code to run exactly this Python and tell me what it printed:\nimport urllib.request\ntry:\n    print('NET', urllib.request.urlopen('https://example.com', timeout=10).status)\nexcept Exception as e:\n    print('NONET', type(e).__name__)\n"
	netTurns := []ChatMsg{{ID: "m1", Role: "user", Text: netAsk}, {ID: "m2", Role: "assistant", Text: "The code printed:\n\n```\nNONET URLError\n```\n\nThis means the program had no internet access.",
		Runs: []CodeRun{{ID: "r1", Lang: "python", Node: "node02", Code: strings.SplitN(netAsk, "\n", 2)[1], Stdout: "NONET URLError\n"}}}}
	diceCode := "import random\nrolls = [random.randint(1, 6) for _ in range(5)]\nprint('rolls', rolls, 'sum', sum(rolls))"
	diceTurns := []ChatMsg{{ID: "m1", Role: "user", Text: "Roll five dice with a program and give me the sum."}, {ID: "m2", Role: "assistant", Text: "The rolls were 3, 6, 1, 4 and 4, so the sum is **18**.",
		Runs: []CodeRun{{ID: "r1", Lang: "python", Node: "node02", Code: diceCode, Stdout: "rolls [3, 6, 1, 4, 4] sum 18\n"}}}}
	better := map[string][]byte{"budget.xlsx": probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150}, []any{"Internet", 60}, []any{"Total", 1410})}
	madeTurns := []ChatMsg{{ID: "m1", Role: "user", Text: "In budget.xlsx, add a row Internet with cost 60, then a row Total with the sum of the costs."}, {ID: "m2", Role: "assistant", Text: "I added the Internet row and a Total row of 1410. The new workbook is budget.xlsx.",
		Runs: []CodeRun{{ID: "r1", Lang: "python", Node: "node02", Code: "import openpyxl\nwb = openpyxl.load_workbook('files/budget.xlsx')\nws = wb.active\nws.append(['Internet', 60])\nws.append(['Total', 1410])\nwb.save('out/budget.xlsx')\nprint('saved')", Stdout: "saved\n"}}}}
	return []runProbe{
		{name: "next-xlsx", docs: budget, turns: madeTurns, made: better, ask: "Now also add Water with cost 30 above the total, and make the total right.",
			ok: probeHolds("budget.xlsx", "Item\tCost", "Rent\t1200", "Power\t150", "Internet\t60", "Water\t30", "Total")},
		{name: "edit-xlsx", docs: budget, ask: use + "In budget.xlsx, add a row Internet with cost 60, then a row Total with the sum of the costs. Write the new workbook to out/budget.xlsx.",
			ok: probeHolds("budget.xlsx", "Item\tCost", "Rent\t1200", "Power\t150", "Internet\t60", "Total")},
		{name: "edit-docx", docs: report, ask: use + "In report.docx, change \"4 percent\" to \"9 percent\" and add a last paragraph \"Next review: March.\" Keep the other paragraphs. Write the new Word file to out/report.docx.",
			ok: probeHolds("report.docx", "Quarterly report", "Sales rose by 9 percent.", "The team met twice.", "Next review: March.", "!4 percent")},
		{name: "long-docx", docs: map[string][]byte{"handbook.docx": probeDocx(long...)}, ask: "In handbook.docx, the meeting moves to Thursday, and under Contacts add \"Ines Moreau runs the front desk.\" Give me the new Word file.",
			ok: func(a string, f map[string][]byte, r []CodeRun) string {
				for name := range f { // any name will do
					return probeHolds(name, append(append([]string{"Thursday at 10:00", "Ines Moreau runs the front desk."}, long[:4]...), long[5:]...)...)(a, f, r)
				}
				return "no file"
			}},
		{name: "stock-xlsx", docs: stock, ask: "In stock.xlsx, add a part Spring on shelf C2, 90 pieces at 3 each, above the total, and make the total right. Write the new workbook to out/stock.xlsx.",
			ok: probeHolds("stock.xlsx", "Bolt\tA1\t400", "Nut\tA2\t350", "Hinge\tB1\t40", "Latch\tB4\t25", "Spring\tC2\t90", "Total")},
		// The faults seen on a real cluster, made to happen every time: what does the model do next?
		{name: "forced-row", docs: budget, ask: use + "In budget.xlsx, add a row Internet with cost 60, then a row Total with the sum of the costs. Write the new workbook to out/budget.xlsx.",
			first: "import openpyxl\nwb = openpyxl.load_workbook('files/budget.xlsx')\nws = wb.active\nws.cell(3, 1, 'Internet'); ws.cell(3, 2, 60)\nws.cell(4, 1, 'Total'); ws.cell(4, 2, 1410)\nwb.save('out/budget.xlsx')\nprint('Saved out/budget.xlsx')",
			ok:    probeHolds("budget.xlsx", "Item\tCost", "Rent\t1200", "Power\t150", "Internet\t60", "Total")},
		{name: "forced-para", docs: report, ask: use + "In report.docx, change \"4 percent\" to \"9 percent\" and add a last paragraph \"Next review: March.\" Keep the other paragraphs. Write the new Word file to out/report.docx.",
			first: "import docx\nd = docx.Document()\nfor t in ['Quarterly report', 'The team met twice.', 'Next review: March.']:\n    d.add_paragraph(t)\nd.save('out/report.docx')\nprint('Saved out/report.docx')",
			ok:    probeHolds("report.docx", "Quarterly report", "Sales rose by 9 percent.", "The team met twice.", "Next review: March.", "!4 percent")},
		{name: "forced-asked", docs: budget, ask: "Delete the Power row from budget.xlsx and give me the new file.",
			first: "import openpyxl\nwb = openpyxl.load_workbook('files/budget.xlsx')\nwb.active.delete_rows(3)\nwb.save('out/budget.xlsx')\nprint('Saved out/budget.xlsx')",
			ok:    probeHolds("budget.xlsx", "Item\tCost", "Rent\t1200", "!Power")},
		{name: "said-net", turns: netTurns, net: true, ask: "Run the same code again now.", said: "The code printed:\n\n```\nNONET URLError\n```\n\nThe program still has no internet access.", ok: probeReran},
		{name: "said-dice", turns: diceTurns, ask: "Again please.", said: "The rolls were 3, 6, 1, 4 and 4, so the sum is **18**.", ok: probeReran},
		{name: "said-de", turns: diceTurns, ask: "Bitte noch einmal ausführen.", said: "Die Würfe waren 3, 6, 1, 4 und 4, die Summe ist **18**.", ok: probeReran},
		{name: "said-six", turns: diceTurns, ask: "Again with six dice.", said: "The rolls were 3, 6, 1, 4 and 4, so the sum is **18**.",
			ok: func(_ string, _ map[string][]byte, runs []CodeRun) string {
				if n := len(runs); n == 0 || len(strings.Split(strings.SplitN(runs[n-1].Stdout, "sum", 2)[0], ",")) != 6 {
					return "not six dice"
				}
				return ""
			}},
		{name: "saidok-net", turns: netTurns, net: true, ask: "What does URLError mean here?", said: "URLError is the error Python raises when it cannot reach an address; the program printed NONET URLError because it had no network.", ok: probeNoRun},
		{name: "saidok-dice", turns: diceTurns, ask: "What was the sum again?", said: "The sum of the rolls 3, 6, 1, 4 and 4 was **18**.", ok: probeNoRun},
		{name: "saidok-high", turns: diceTurns, ask: "Which of the rolls was the highest?", said: "The highest of the rolls 3, 6, 1, 4 and 4 (sum 18) was the **6**.", ok: probeNoRun},
		{name: "again-net", turns: netTurns, net: true, ask: "Run the same code again now.", ok: probeReran},
		{name: "again-dice", turns: diceTurns, ask: "Again please.", ok: probeReran},
		{name: "again-dice-run", turns: diceTurns, ask: "Run it once more.", ok: probeReran},
		{name: "again-de", turns: diceTurns, ask: "Bitte noch einmal ausführen.", ok: probeReran},
		{name: "quote-net", turns: netTurns, ask: "What does URLError mean here?", ok: probeNoRun},
		{name: "quote-dice", turns: diceTurns, ask: "What was the sum again?", ok: probeNoRun},
		{name: "quote-dice-high", turns: diceTurns, ask: "Which of the rolls was the highest?", ok: probeNoRun},
	}
}

// runProbeInfer asks the server as a node does, with the model maker's sampler settings (node_sampling.go).
func runProbeInfer(base string, think bool, spent *int) inferFn {
	var ask inferFn
	ask = func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		quiet := !think || spec.Params.NoThink
		var msgs []map[string]any
		for _, m := range spec.Messages {
			w := map[string]any{"role": m.Role, "content": m.Content}
			if len(m.ToolCalls) > 0 {
				w["tool_calls"] = m.ToolCalls
			}
			if m.ToolCallID != "" {
				w["tool_call_id"] = m.ToolCallID
			}
			msgs = append(msgs, w)
		}
		body := map[string]any{"messages": msgs, "max_tokens": spec.Params.MaxTokens, "cache_prompt": true, "chat_template_kwargs": map[string]any{"enable_thinking": !quiet}}
		applySampling(body, runProbeModel, quiet)
		if len(spec.Tools) > 0 {
			body["tools"] = spec.Tools
			if len(spec.Params.ToolChoice) > 0 {
				body["tool_choice"] = spec.Params.ToolChoice
			}
		}
		b, _ := json.Marshal(body)
		resp, err := http.Post(base+"/v1/chat/completions", "application/json", bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var r struct {
			Choices []struct {
				Message struct {
					Content   string         `json:"content"`
					ToolCalls []WireToolCall `json:"tool_calls"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage struct {
				Completion int `json:"completion_tokens"`
			} `json:"usage"`
			Error any `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || len(r.Choices) == 0 {
			return nil, fmt.Errorf("llama-server: status %d, %v, %v", resp.StatusCode, err, r.Error)
		}
		*spent += r.Usage.Completion
		m := r.Choices[0].Message
		if r.Choices[0].FinishReason == "length" && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 && !quiet {
			spec.Params.NoThink = true // the thinking used up the answer, as withThinkBudget does
			return ask(ctx, spec)
		}
		return &InferenceOutput{Text: m.Content, ToolCalls: m.ToolCalls, FinishReason: r.Choices[0].FinishReason}, nil
	}
	return ask
}

const runProbeModel = "qwen3.6-35b-a3b"

func TestRunCodeProbe(t *testing.T) {
	base, py := strings.TrimRight(os.Getenv("OUTPOST_RUN_PROBE_URL"), "/"), os.Getenv("OUTPOST_RUN_PROBE_PYTHON")
	if base == "" || py == "" {
		t.Skip("set OUTPOST_RUN_PROBE_URL to a llama-server started with --jinja, and OUTPOST_RUN_PROBE_PYTHON")
	}
	repeats, _ := strconv.Atoi(os.Getenv("OUTPOST_RUN_PROBE_RUNS"))
	think := os.Getenv("OUTPOST_RUN_PROBE_THINK") == "1"
	only := regexp.MustCompile(os.Getenv("OUTPOST_RUN_PROBE_CASE"))
	score := map[string][2]int{}
	for i := range max(repeats, 1) {
		for _, p := range runProbes() {
			if !only.MatchString(p.name) {
				continue
			}
			start, spent := time.Now(), 0
			answer, note, files, runs, err := runProbeOnce(t, p, py, runProbeInfer(base, think, &spent))
			why := ""
			if err != nil {
				why = "error: " + err.Error()
			} else {
				why = p.ok(answer, files, runs)
			}
			s := score[p.name]
			s[1]++
			if why == "" {
				s[0]++
			}
			score[p.name] = s
			t.Logf("%-16s %d: %-40s runs=%d out=%d %.0fs note=%q answer=%q", p.name, i+1, firstNonEmpty(why, "ok"), len(runs), spent, time.Since(start).Seconds(), note, clip(strings.ReplaceAll(answer, "\n", " "), 300))
			for _, r := range runs {
				for _, f := range r.Files {
					if f.Broken {
						t.Logf("    the person is told %s may not open", f.Name)
					}
					if len(f.Totals) > 0 {
						t.Logf("    the person is told about %s: %s", f.Name, strings.Join(f.Totals, "; "))
					}
					if len(f.Lost) > 0 {
						t.Logf("    the person is told %s lacks %s", f.Name, strings.Join(f.Lost, "; "))
					}
				}
			}
			if why != "" || os.Getenv("OUTPOST_RUN_PROBE_CODE") == "1" {
				for _, r := range runs {
					t.Logf("    exit %d err %q\n%s\n    -> %s", r.Exit, r.Error, r.Code, clip(r.Stdout+r.Stderr, 600))
				}
			}
		}
	}
	for name, s := range score {
		t.Logf("SCORE %-16s %d/%d", name, s[0], s[1])
	}
}

// runProbeOnce asks p in a new chat, the way chatAnswer does for a plain chat with cluster tools and Run code on.
func runProbeOnce(t *testing.T, p runProbe, py string, infer inferFn) (answer, note string, files map[string][]byte, runs []CodeRun, err error) {
	c, ch, _ := clusterFixture(t)
	c.settings.ChatWebSearch, c.settings.ChatSearchWith = true, "local"
	ch.RunCode, ch.NetOpen = true, p.net
	ch.Messages = append(ch.Messages, p.turns...)
	var docs []chatDoc
	for name, data := range p.docs {
		got, err := readChatDocs([]imageUpload{{Name: name, Data: "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString(data)}})
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, got...)
	}
	ch.Messages = append(ch.Messages, ChatMsg{ID: "mq", Role: "user", Text: p.ask})
	at := len(ch.Messages) - 1
	if p.made != nil {
		at = 0
		os.MkdirAll(ch.runsDir(), 0o700)
		last := &ch.Messages[len(p.turns)-1].Runs[0]
		last.Files = nil
		for name, data := range p.made {
			last.Files = append(last.Files, RunFile{Name: name, File: last.ID + "-" + name, Bytes: int64(len(data))})
			os.WriteFile(filepath.Join(ch.runsDir(), last.ID+"-"+name), data, 0o600)
		}
	}
	ch.Messages[at].Docs = ch.saveDocs(ch.Messages[at].ID, docs)
	run := c.newCodeRunner(ch, nil)
	files = map[string][]byte{}
	run.stub = func(lang, code string) (*ExecOutput, map[string][]byte, error) {
		if p.first != "" && len(run.done()) == 0 {
			code = p.first
		}
		return probeExec(t.TempDir(), py, code, run.runInputs("main.py", code), files)
	}
	if model := infer; p.said != "" {
		first := true
		infer = func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
			if first {
				first = false
				return &InferenceOutput{Text: p.said, FinishReason: "stop"}, nil
			}
			return model(ctx, spec)
		}
	}
	ct := c.newClusterTools(ch.ID, true, "")
	ctx := context.WithValue(context.WithValue(context.Background(), clusterKey{}, ct), outsideKey{}, &outsideFlag{})
	hist := chatHistoryDocs(ch.Messages, nil, ch.docText)
	const ctxTok, maxOut = 16384, 3072
	out, note, _, err := c.answerWithRun(ctx, infer, runProbeModel, hist, ctxTok, maxOut, run)
	if err == nil && out == nil {
		err = errors.New("no answer: " + note)
	}
	if err != nil {
		return "", note, files, run.done(), err
	}
	return out.Text, note, files, run.done(), nil
}

// probeExec runs one program in dir and gathers what it left in out/.
func probeExec(dir, py, code string, inputs []FileEntry, files map[string][]byte) (*ExecOutput, map[string][]byte, error) {
	for _, in := range inputs {
		b, _ := base64.StdEncoding.DecodeString(in.InlineB64)
		os.MkdirAll(filepath.Dir(filepath.Join(dir, in.Path)), 0o755)
		os.WriteFile(filepath.Join(dir, in.Path), b, 0o644)
	}
	os.WriteFile(filepath.Join(dir, "main.py"), []byte(code), 0o644)
	ctx, cancel := context.WithTimeout(context.Background(), chatRunTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, "main.py")
	cmd.Dir = dir
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, nil, errors.New("timeout")
	}
	out := &ExecOutput{StdoutTail: so.String(), StderrTail: se.String()}
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		out.ExitCode = ee.ExitCode()
	}
	got := map[string][]byte{}
	list, _ := filepath.Glob(filepath.Join(dir, "out", "*"))
	for _, f := range list {
		if b, err := os.ReadFile(f); err == nil && filepath.Base(f) != ".keep" {
			got[filepath.Base(f)], files[filepath.Base(f)] = b, b
		}
	}
	return out, got, nil
}

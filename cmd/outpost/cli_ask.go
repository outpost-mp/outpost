package main

// `outpost ask "PROMPT"`: one answer from the cluster, streamed to the terminal through the OpenAI-compatible
// /v1/chat/completions route. Piped input is added below the prompt (`git diff | outpost ask "review this"`). It works
// with a Chat only token as well as Full access, and keeps nothing: no chat is saved on the controller.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// cliStdin is where piped input comes from; tests replace both.
var (
	cliStdin      io.Reader = os.Stdin
	cliStdinPiped           = func() bool {
		fi, err := os.Stdin.Stat()
		// Only a pipe or a redirected file: a terminal, or nothing at all (a service, a cron job), is not read.
		return err == nil && (fi.Mode()&os.ModeNamedPipe != 0 || fi.Mode().IsRegular())
	}
)

// cliStdinHint is how long ask waits for piped input before it says what it is waiting for.
var cliStdinHint = 3 * time.Second

// cliMaxStdin caps piped input: a local model's context holds far less, and a runaway pipe should not fill memory.
const cliMaxStdin = 1 << 20

func cliAsk(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	model := fs.String("model", "auto", "a loaded `model` (outpost models), or auto")
	system := fs.String("system", "", "a system `prompt`")
	think := fs.Bool("think", false, "also print a thinking model's reasoning (to stderr)")
	timeout := fs.Duration("timeout", 10*time.Minute, "give up after this long")
	noStdin := fs.Bool("no-stdin", false, "do not read piped input (for scripts whose stdin is a pipe that stays open)")
	pos, c, code := cliStart("ask", `"PROMPT" [--model M] [--system TEXT] [--think] [--timeout 10m]  (piped input is added below the prompt)`, fs, &cc, args, 0, -1, out, errOut)
	if c == nil {
		return code
	}
	prompt := strings.TrimSpace(strings.Join(pos, " "))
	if prompt == "-" {
		prompt = ""
	}
	if !*noStdin && cliStdinPiped() {
		// A pipe that nobody closes (some terminals and scripts) would wait forever without a word.
		hinted := make(chan struct{})
		hint := time.AfterFunc(cliStdinHint, func() {
			defer close(hinted)
			fmt.Fprintln(errOut, "waiting for piped input to end (use --no-stdin if there is none)...")
		})
		b, err := io.ReadAll(io.LimitReader(cliStdin, cliMaxStdin+1))
		if !hint.Stop() {
			<-hinted // errOut is written by one goroutine at a time
		}
		if err != nil {
			fmt.Fprintln(errOut, "error: reading input:", explainErr(err))
			return 2
		}
		if len(b) > cliMaxStdin {
			fmt.Fprintln(errOut, "error: the piped input is larger than 1 MB")
			return 2
		}
		if in := strings.TrimSpace(string(b)); in != "" {
			if prompt == "" {
				prompt = in
			} else {
				prompt += "\n\n" + in
			}
		}
	}
	if prompt == "" {
		fmt.Fprintln(errOut, `usage: outpost ask "PROMPT", or pipe text into outpost ask`)
		return 2
	}
	msgs := []map[string]string{}
	if *system != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": *system})
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": prompt})
	body, _ := json.Marshal(map[string]any{"model": *model, "stream": !cc.asJSON, "messages": msgs})
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return 2
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	long := *c.http
	long.Timeout = 0 // a slow node can take minutes to answer; the context's deadline is the limit
	resp, err := long.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(errOut, "timeout: no answer in", *timeout)
			return cliTimeout
		}
		fmt.Fprintln(errOut, "error:", explainErr(c.explain(err)))
		return cliConnError
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		fmt.Fprintln(errOut, "error:", apiError(resp.StatusCode, b))
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return cliConnError
		}
		return cliFailed
	}
	if cc.asJSON {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return cliFailed
		}
		fmt.Fprintln(out, strings.TrimSpace(string(b)))
		return cliOK
	}
	err = readAskStream(resp.Body, out, errOut, *think)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(errOut, "\ntimeout: the answer did not finish in", *timeout)
			return cliTimeout
		}
		fmt.Fprintln(errOut, "\nerror:", err)
		return cliFailed
	}
	return cliOK
}

// readAskStream prints the content deltas of an OpenAI-style SSE stream and ends the answer with a newline.
func readAskStream(r io.Reader, out, errOut io.Writer, think bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	wrote, thought, done := false, false, false
	said, silent := false, false // some text that is not blank; some thinking, shown or not
	var last byte
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			done = true
			break
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if ev.Error != nil {
			return errors.New(plainText(withoutErrCode(ev.Error.Message)))
		}
		for _, ch := range ev.Choices {
			if think && ch.Delta.ReasoningContent != "" {
				fmt.Fprint(errOut, plainText(ch.Delta.ReasoningContent))
				thought = true
			}
			if ch.Delta.ReasoningContent != "" {
				silent = true
			}
			if text := plainText(ch.Delta.Content); text != "" {
				if thought && !wrote {
					fmt.Fprintln(errOut)
				}
				fmt.Fprint(out, text)
				last = text[len(text)-1]
				wrote = true
				said = said || strings.TrimSpace(text) != ""
			}
			if ch.FinishReason != "" {
				done = true
			}
		}
	}
	if wrote && last != '\n' {
		fmt.Fprintln(out)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if !done {
		return errors.New("the answer stopped before it finished: ask again, and check the node on the Nodes page if it keeps happening")
	}
	switch {
	case said:
	case silent:
		return errors.New("the model thought about it but never wrote an answer: ask again, or pick another model with --model")
	default:
		return errors.New("the model sent an empty answer: ask again, or pick another model with --model")
	}
	return nil
}

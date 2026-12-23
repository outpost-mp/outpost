package mcprun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The program under test is this test binary itself.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "fake-server" {
		fakeServer(os.Args[2])
		return
	}
	os.Exit(m.Run())
}

func fakeServer(how string) {
	in := bufio.NewReaderSize(os.Stdin, 4<<20)
	fmt.Fprintln(os.Stderr, "starting\x1b[31m red")
	if how == "deaf" {
		time.Sleep(time.Minute)
	}
	for {
		l, err := in.ReadBytes('\n')
		if err != nil {
			return
		}
		var q struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(l, &q)
		if q.Method == "" { // our answer to its own question
			fmt.Printf(`{"jsonrpc":"2.0","method":"note"}` + "\n")
			fmt.Fprintf(os.Stderr, "told %s%s\n", q.Result, q.Error)
			continue
		}
		switch how {
		case "echo":
			fmt.Println("not json, a log line")
			fmt.Printf(`{"jsonrpc":"2.0","id":999,"result":"made up"}` + "\n")
			fmt.Printf(`{"jsonrpc":"2.0","id":"a","method":"ping"}` + "\n")
			fmt.Printf(`{"jsonrpc":"2.0","id":"b","method":"sampling/createMessage"}` + "\n")
			if q.ID != nil {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":%q}`+"\n", q.ID, q.Method)
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":"twice"}`+"\n", q.ID)
			}
		case "big":
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":%q}`+"\n", q.ID, strings.Repeat("x", 3<<20))
		case "flood":
			for {
				fmt.Println(`{"jsonrpc":"2.0","method":"note"}`)
			}
		case "die":
			fmt.Fprintln(os.Stderr, "no key given")
			os.Exit(3)
		case "late": // the first answer comes after the second question
			if string(q.ID) == "2" {
				fmt.Printf(`{"jsonrpc":"2.0","id":1,"result":"old"}` + "\n")
				fmt.Printf(`{"jsonrpc":"2.0","id":2,"result":"new"}` + "\n")
			}
		case "odd": // questions that are none, and blank lines
			fmt.Print("\n  \n[1]\n7\n" + `{"jsonrpc":"2.0","id":null,"method":"x"}` + "\n" + `{"jsonrpc":"2.0","id":"` + strings.Repeat("i", 300) + `","method":"x"}` + "\n")
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"method":"ping","result":"a question, not an answer"}`+"\n", q.ID)
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":"real"}`+"\n", q.ID)
		case "leave": // answers without a line end, and goes
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":"last"}`, q.ID)
			return
		case "silent":
		}
	}
}

func start(t *testing.T, how string, idle, limit time.Duration) *Run {
	t.Helper()
	cmd := exec.Command(os.Args[0], "fake-server", how)
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = inR
	out, _ := cmd.StdoutPipe()
	errs, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	inR.Close()
	r := Start(Proc{Stdin: inW, Stdout: out, Stderr: errs, Kill: func() { _ = cmd.Process.Kill() },
		Wait: func() int { st, _ := cmd.Process.Wait(); return st.ExitCode() }}, idle, limit)
	t.Cleanup(func() { r.Stop(); r.End(); inW.Close() })
	return r
}

func ask(r *Run, id string) (string, error) {
	b, err := r.Call(context.Background(), []byte(`{"jsonrpc":"2.0","id":`+id+`,"method":"tools/list"}`))
	return string(b), err
}

func TestOnlyAnswersGetThrough(t *testing.T) {
	r := start(t, "echo", time.Minute, 10*time.Second)
	for i := range 20 {
		got, err := ask(r, fmt.Sprintf(`"c%d"`, i))
		if err != nil || got != fmt.Sprintf(`{"id":"c%d","jsonrpc":"2.0","result":"tools/list"}`, i) {
			t.Fatalf("%q %v", got, err)
		}
	}
	if b, err := r.Call(context.Background(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); b != nil || err != nil {
		t.Errorf("%q %v", b, err)
	}
	_, _ = ask(r, "1")
	time.Sleep(100 * time.Millisecond)
	r.Stop()
	e := r.End()
	if e.Reason != "" || !strings.Contains(e.Stderr, "told {}") || !strings.Contains(e.Stderr, "not supported") || strings.Contains(e.Stderr, "\x1b") {
		t.Errorf("%+v", e)
	}
	if _, err := ask(r, "1"); !errors.Is(err, ErrEnded) {
		t.Errorf("after the end: %v", err)
	}
}

func TestGoingOverALimitEndsIt(t *testing.T) {
	for how, want := range map[string]string{"big": "larger than 2 MB", "flood": "flood", "die": "code 3"} {
		r := start(t, how, time.Minute, 20*time.Second)
		if _, err := ask(r, "1"); !errors.Is(err, ErrEnded) {
			t.Errorf("%s: %v", how, err)
		}
		if e := r.End(); !strings.Contains(e.Reason, want) {
			t.Errorf("%s: %+v", how, e)
		} else if how == "die" && !strings.Contains(e.Stderr, "no key given") {
			t.Errorf("its last words are lost: %+v", e)
		}
	}
}

func TestTimesOutAndGoesIdle(t *testing.T) {
	r := start(t, "silent", 600*time.Millisecond, 200*time.Millisecond)
	if _, err := ask(r, "1"); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Call(ctx, []byte(`{"id":1,"method":"x"}`)); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	select {
	case <-r.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("still there although nobody uses it")
	}
	if e := r.End(); e.Reason != "" {
		t.Errorf("%+v", e)
	}
}

func TestTooManyAtOnce(t *testing.T) {
	r := start(t, "silent", time.Minute, 2*time.Second)
	errs := make(chan error, maxOpen+1)
	for i := range maxOpen + 1 {
		go func() { _, err := ask(r, fmt.Sprint(i)); errs <- err }()
	}
	if err := <-errs; !errors.Is(err, ErrBusy) {
		t.Errorf("%v", err)
	}
}

func TestProgramThatDoesNotRead(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the write limit")
	}
	r := start(t, "deaf", time.Minute, 30*time.Second)
	_, err := r.Call(context.Background(), []byte(`{"id":1,"method":"x","params":"`+strings.Repeat("x", 1<<20)+`"}`))
	if !errors.Is(err, ErrEnded) || !strings.Contains(r.End().Reason, "stopped reading") {
		t.Errorf("%v %+v", err, r.End())
	}
}

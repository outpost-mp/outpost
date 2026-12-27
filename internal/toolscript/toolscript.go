// Package toolscript runs a short Python-like script that calls tools as functions and hands back only
// what it prints. The language is Starlark: it has no files, no network, no imports and no clock, so the
// only things a script can reach are the functions it is given. Each tool call goes to the caller's own
// function, which is where permissions are checked; this package never runs a tool itself.
//
// The interpreter is github.com/canonical/starlark, the fork that counts steps and allocations
// (x = x * x in a loop, "a" * 10**9). It does not count everything: comparing or printing a list that
// holds itself many times over runs inside the interpreter's own Go code, where no limit and no cancel
// reaches. So callers run scripts with RunChild (child.go), in a process of their own that can be
// killed; Run alone is for that child and for tests.
package toolscript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"runtime/metrics"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	sjson "github.com/canonical/starlark/lib/json"
	"github.com/canonical/starlark/resolve"
	"github.com/canonical/starlark/starlark"
	"github.com/canonical/starlark/starlarkstruct"
	"github.com/canonical/starlark/syntax"
)

// Tool is one function a script may call.
type Tool struct {
	Name     string
	Required []string // arguments given by position map onto these, in order
	// Alias is a second, shorter name the script may use (a connector's tool without the connector's
	// prefix). It is ignored when it is not a plain name or another tool or built-in has it.
	Alias string
}

// Limits bound one script. Zero values take the defaults.
type Limits struct {
	MaxCalls  int   // tool calls
	MaxSteps  int64 // interpreter steps
	MaxAllocs int64 // bytes the script may allocate, tool results included
	MaxOutput int   // bytes of printed text kept
	MaxSource int   // bytes of script text
	// MaxCompute is how long the script itself may run, not counting the time its tool calls take (a tool
	// may wait for a person). MaxHeapGrowth is how far the process's heap may grow while the script runs.
	// Both back up the counted limits: the interpreter does not count every copy it makes (a slice of a
	// long list, for one), so a script could otherwise stay under MaxAllocs and MaxSteps and still take
	// gigabytes or minutes.
	MaxCompute    time.Duration
	MaxHeapGrowth int64
}

func (l Limits) withDefaults() Limits {
	if l.MaxCalls <= 0 {
		l.MaxCalls = 10
	}
	if l.MaxSteps <= 0 {
		l.MaxSteps = 1_000_000
	}
	if l.MaxAllocs <= 0 {
		l.MaxAllocs = 32 << 20
	}
	if l.MaxCompute <= 0 {
		l.MaxCompute = 10 * time.Second
	}
	if l.MaxHeapGrowth <= 0 {
		l.MaxHeapGrowth = 256 << 20
	}
	if l.MaxOutput <= 0 {
		l.MaxOutput = 64_000
	}
	if l.MaxSource <= 0 {
		l.MaxSource = 8_000
	}
	return l
}

// Call is one tool call a script made.
type Call struct {
	Name string
	Args string // a JSON object
}

// Result is what a script did. Calls lists every tool call that was started, also when Err is set:
// those calls happened and are not undone.
type Result struct {
	Output string // what the script printed
	Cut    bool   // Output was longer than MaxOutput
	Calls  []Call
	Err    string // "" when the script ran to its end
	// Stopped: the caller's CallFunc ended the script (a person said no to a call). Err is set too.
	Stopped bool
	// Compute is how long the script itself ran, tool calls not counted. RunChild fills it in.
	Compute time.Duration
}

// CallFunc runs one tool and returns the text a model would see for it. stop ends the script there:
// the text is kept as the reason.
type CallFunc func(ctx context.Context, name, argsJSON string) (text string, stop bool)

// Exit codes of the child process when its own watchdog ends it (child.go).
const (
	exitTooLong = 3
	exitTooBig  = 4
)

const safe = starlark.CPUSafe | starlark.MemSafe

var fileOpts = &syntax.FileOptions{Set: true, While: true, TopLevelControl: true, GlobalReassign: true, Recursion: true}

// Run executes src. It returns when the script ends, fails, passes a limit or ctx is done.
func Run(ctx context.Context, src string, tools []Tool, call CallFunc, lim Limits) Result {
	return run(ctx, src, tools, call, lim, nil)
}

// run is Run; hardExit, when set, ends the whole process (the child) if the script will not stop.
func run(ctx context.Context, src string, tools []Tool, call CallFunc, lim Limits, hardExit func(code int)) (res Result) {
	lim = lim.withDefaults()
	var out strings.Builder
	defer func() {
		if r := recover(); r != nil {
			res.Output = out.String()
			res.Err = clip(fmt.Sprintf("Error: the script could not be run (%v)", r), 300)
		}
	}()
	src = Unfence(src)
	if strings.TrimSpace(src) == "" {
		res.Err = "the script is empty"
		return res
	}
	if len(src) > lim.MaxSource {
		res.Err = fmt.Sprintf("the script is too long (%d characters, at most %d). Write a shorter one.", len(src), lim.MaxSource)
		return res
	}
	orig := src
	src, err := prepare(src)
	if err != nil {
		res.Err = err.Error()
		return res
	}

	thread := &starlark.Thread{Name: "toolscript"}
	thread.SetParentContext(ctx)
	defer thread.Cancel("done") // frees the context watcher
	thread.SetMaxSteps(lim.MaxSteps)
	thread.SetMaxAllocs(lim.MaxAllocs)
	thread.RequireSafety(safe)
	emit := func(msg string) {
		if room := lim.MaxOutput - out.Len(); room <= 0 {
			res.Cut = true
		} else if len(msg)+1 > room {
			out.WriteString(strings.ToValidUTF8(msg[:room-1], ""))
			out.WriteByte('\n')
			res.Cut = true
		} else {
			out.WriteString(msg)
			out.WriteByte('\n')
		}
	}
	thread.Print = func(_ *starlark.Thread, msg string) { emit(msg) }

	// The watchdog (see Limits.MaxCompute): it stops a script that computes too long or grows the heap too far.
	var inCall atomic.Bool
	var stopped atomic.Value // why the watchdog stopped the script
	quit := make(chan struct{})
	defer close(quit)
	go watch(thread, lim, &inCall, &stopped, quit, hardExit)

	pre := starlark.StringDict{}
	for k, v := range helpers() {
		pre[k] = v
	}
	invoke := func(th *starlark.Thread, name string, required []string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if err := ctx.Err(); err != nil {
			return nil, errors.New("stopped")
		}
		if len(res.Calls) >= lim.MaxCalls {
			return nil, fmt.Errorf("a script may make at most %d tool calls", lim.MaxCalls)
		}
		a, err := callArgs(name, required, args, kwargs)
		if err != nil {
			return nil, err
		}
		js, err := json.Marshal(a)
		if err != nil {
			return nil, fmt.Errorf("%s: the arguments cannot be sent (%v)", name, err)
		}
		res.Calls = append(res.Calls, Call{Name: name, Args: string(js)})
		inCall.Store(true)
		text, stop := call(ctx, name, string(js))
		inCall.Store(false)
		if stop {
			res.Stopped = true
			stopped.Store(text)
			return nil, errors.New("stopped")
		}
		if err := th.AddAllocs(starlark.SafeInt(len(text) + 64)); err != nil {
			return nil, err
		}
		return newToolResult(th, jsonDecode, text), nil
	}
	byName := map[string]Tool{}
	for _, t := range tools {
		t := t
		byName[t.Name] = t
		if !free(pre, t.Name) {
			continue // still reachable through call("name", ...)
		}
		pre[t.Name] = starlark.NewBuiltinWithSafety(t.Name, safe, func(th *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			return invoke(th, t.Name, t.Required, args, kwargs)
		})
	}
	aliases := map[string]int{}
	for _, t := range tools {
		aliases[t.Alias]++
	}
	for _, t := range tools {
		t := t
		if !free(pre, t.Alias) || aliases[t.Alias] != 1 {
			continue
		}
		if _, isTool := byName[t.Alias]; isTool {
			continue
		}
		pre[t.Alias] = starlark.NewBuiltinWithSafety(t.Alias, safe, func(th *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			return invoke(th, t.Name, t.Required, args, kwargs)
		})
	}
	pre["call"] = starlark.NewBuiltinWithSafety("call", safe, func(th *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if len(args) == 0 {
			return nil, errors.New(`call: give the tool's name first, e.g. call("read_page", url="https://example.com")`)
		}
		name, ok := starlark.AsString(args[0])
		t, known := byName[name]
		if !known {
			for _, c := range tools { // the short name works here too, when only one tool has it
				if c.Alias == name && aliases[name] == 1 {
					t, known = c, true
				}
			}
		}
		if !ok || !known {
			if !ok {
				name = "of type " + args[0].Type()
			}
			return nil, fmt.Errorf("call: there is no tool named %s. The tools are: %s", clip(name, 80), toolNames(tools))
		}
		return invoke(th, t.Name, t.Required, args[1:], kwargs)
	})

	fail := func(err error) Result {
		res.Output = out.String()
		res.Err = explain(err, orig, tools)
		if why, _ := stopped.Load().(string); why != "" {
			res.Err = why
		}
		if ctx.Err() != nil {
			res.Err = "stopped"
		}
		return res
	}
	f, err := fileOpts.Parse("script", src, 0)
	if err != nil {
		return fail(err)
	}
	// A script that ends in a bare expression means "this is the result", as in a notebook: print it.
	var tail syntax.Expr
	if n := len(f.Stmts); n > 0 {
		if es, ok := f.Stmts[n-1].(*syntax.ExprStmt); ok && !isPrintCall(es.X) {
			tail, f.Stmts = es.X, f.Stmts[:n-1]
		}
	}
	prog, err := starlark.FileProgram(f, pre.Has)
	if err != nil {
		return fail(err)
	}
	globals, err := prog.Init(thread, pre)
	if err != nil {
		return fail(err)
	}
	if tail != nil {
		env := starlark.StringDict{}
		for k, v := range pre {
			env[k] = v
		}
		for k, v := range globals {
			env[k] = v
		}
		v, err := starlark.EvalExprOptions(fileOpts, thread, tail, env)
		if err != nil {
			return fail(err)
		}
		if s, ok := starlark.AsString(v); ok {
			emit(s)
		} else if r, ok := v.(*toolResult); ok {
			emit(r.text)
		} else if v != starlark.None {
			emit(v.String())
		}
	}
	res.Output = out.String()
	return res
}

const watchEvery = 10 * time.Millisecond

// hardGrace is how long a script that was told to stop has to do so before its process is ended.
const hardGrace = time.Second

var heapMetric = "/memory/classes/heap/objects:bytes"

func heapBytes() int64 {
	sample := []metrics.Sample{{Name: heapMetric}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return int64(sample[0].Value.Uint64())
}

// processBytes is what the whole process holds from the system: heap, stacks and the runtime's own.
func processBytes() int64 {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 || s[1].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return int64(s[0].Value.Uint64()) - int64(s[1].Value.Uint64())
}

// watch cancels the thread when the script has computed for MaxCompute or the heap has grown by
// MaxHeapGrowth since it started. Before blaming the script for memory it collects garbage once.
//
// Cancelling only works between the interpreter's steps. With hardExit (in the child process) a script
// that is still running hardGrace after it was told to stop, or whose process holds twice the limit
// (stacks included, which the heap figure leaves out), takes the process with it. That check runs on a goroutine of its own, so a slow collection here does
// not hold it up.
func watch(thread *starlark.Thread, lim Limits, inCall *atomic.Bool, stopped *atomic.Value, quit <-chan struct{}, hardExit func(int)) {
	base := heapBytes()
	if hardExit != nil {
		base = 0 // the child's heap is all the script's
		go func() {
			tick := time.NewTicker(watchEvery)
			defer tick.Stop()
			for {
				select {
				case <-quit:
					return
				case <-tick.C:
					if processBytes() > 2*lim.MaxHeapGrowth {
						hardExit(exitTooBig)
					}
				}
			}
		}()
	}
	var busy time.Duration
	last := time.Now()
	var told time.Time // when the script was told to stop
	code := 0
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	for {
		select {
		case <-quit:
			return
		case <-tick.C:
		}
		now := time.Now()
		step := now.Sub(last)
		last = now
		if inCall.Load() {
			continue
		}
		if !told.IsZero() {
			if hardExit != nil && now.Sub(told) > hardGrace {
				hardExit(code)
			}
			continue
		}
		if busy += step; busy > lim.MaxCompute {
			stopped.Store(errTooLong)
			thread.Cancel("ran too long")
			told, code = now, exitTooLong
			continue
		}
		if h := heapBytes(); h-base > lim.MaxHeapGrowth {
			runtime.GC()
			if h = heapBytes(); h-base > lim.MaxHeapGrowth/2 {
				stopped.Store(errTooBig)
				thread.Cancel("too much memory")
				told, code = time.Now(), exitTooBig
			}
			last = time.Now()
		}
	}
}

const (
	errTooLong = "Error: the script ran too long and was stopped. Do less in one script."
	errTooBig  = "Error: the script used too much memory and was stopped. Keep less text in variables."
)

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}

// Unfence takes a Markdown code fence off a script a model wrapped in one.
func Unfence(src string) string {
	s := strings.TrimSpace(src)
	if !strings.HasPrefix(s, "```") {
		return src
	}
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[nl+1:]
	} else {
		return ""
	}
	if end := strings.LastIndex(s, "```"); end >= 0 && strings.TrimSpace(s[end+3:]) == "" {
		s = s[:end]
	}
	return s
}

// free: name can be given to a tool, because it is a plain name that no built-in (print, len, json) has.
func free(pre starlark.StringDict, name string) bool {
	if !isIdent(name) {
		return false
	}
	_, taken := pre[name]
	_, builtin := starlark.Universe[name]
	return !taken && !builtin
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func isPrintCall(x syntax.Expr) bool {
	c, ok := x.(*syntax.CallExpr)
	if !ok {
		return false
	}
	id, ok := c.Fn.(*syntax.Ident)
	return ok && id.Name == "print"
}

func toolNames(tools []Tool) string {
	n := make([]string, len(tools))
	for i, t := range tools {
		n[i] = t.Name
	}
	sort.Strings(n)
	return strings.Join(n, ", ")
}

// callArgs turns a call's arguments into the JSON object a tool takes.
func callArgs(name string, required []string, args starlark.Tuple, kwargs []starlark.Tuple) (map[string]any, error) {
	out := map[string]any{}
	left := maxArgValues
	if len(args) == 1 && len(kwargs) == 0 {
		if d, ok := args[0].(*starlark.Dict); ok { // tool({"a": 1}), as the arguments are written in a direct call
			v, err := toGo(d, 0, &left)
			if err != nil {
				return nil, fmt.Errorf("%s: %v", name, err)
			}
			return v.(map[string]any), nil
		}
	}
	if len(args) > len(required) {
		return nil, fmt.Errorf("%s: pass the arguments by name, e.g. %s(%s)", name, name, exampleArgs(required))
	}
	for i, a := range args {
		v, err := toGo(a, 0, &left)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		out[required[i]] = v
	}
	for _, kv := range kwargs {
		k, _ := starlark.AsString(kv[0])
		v, err := toGo(kv[1], 0, &left)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %v", name, k, err)
		}
		out[k] = v
	}
	return out, nil
}

func exampleArgs(required []string) string {
	if len(required) == 0 {
		return "name=value"
	}
	p := make([]string, len(required))
	for i, r := range required {
		p[i] = r + "=..."
	}
	return strings.Join(p, ", ")
}

// maxArgValues is how many values one call's arguments may hold, nested ones counted each time they are
// reached: a list that holds itself 30 times, 18 levels deep, is a few kilobytes to the script and 30^18
// values to a walk.
const maxArgValues = 20_000

// maxArgBytes is how much text one call's arguments may hold, a string counted each time it is reached.
const maxArgBytes = 1 << 20

// toGo converts a script value into what encoding/json writes. left counts down the values still allowed.
func toGo(v starlark.Value, depth int, left *int) (any, error) {
	if depth > 20 {
		return nil, errors.New("the value is nested too deeply")
	}
	*left--
	switch x := v.(type) { // text counts by its length, in units of maxArgBytes/maxArgValues
	case starlark.String:
		*left -= len(x) / (maxArgBytes / maxArgValues)
	case *toolResult:
		*left -= len(x.text) / (maxArgBytes / maxArgValues)
	}
	if *left < 0 {
		return nil, errors.New("the arguments are too large")
	}
	switch x := v.(type) {
	case starlark.NoneType:
		return nil, nil
	case starlark.Bool:
		return bool(x), nil
	case starlark.String:
		return string(x), nil
	case *toolResult:
		return x.text, nil
	case starlark.Int:
		if i, ok := x.Int64(); ok {
			return i, nil
		}
		return x.String(), nil
	case starlark.Float:
		if f := float64(x); !math.IsInf(f, 0) && !math.IsNaN(f) {
			return f, nil
		}
		return nil, errors.New("a number that is not finite cannot be sent")
	case *starlark.List:
		out := make([]any, 0, x.Len())
		for i := 0; i < x.Len(); i++ {
			e, err := toGo(x.Index(i), depth+1, left)
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, nil
	case starlark.Tuple:
		out := make([]any, 0, len(x))
		for _, it := range x {
			e, err := toGo(it, depth+1, left)
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, nil
	case *starlark.Dict:
		out := map[string]any{}
		for _, it := range x.Items() {
			k, ok := starlark.AsString(it[0])
			if !ok {
				return nil, errors.New("argument names must be text")
			}
			e, err := toGo(it[1], depth+1, left)
			if err != nil {
				return nil, err
			}
			out[k] = e
		}
		return out, nil
	}
	return nil, fmt.Errorf("a value of type %s cannot be sent to a tool", v.Type())
}

// helpers are the few names beyond Starlark's own that models reach for.
func helpers() starlark.StringDict {
	dec := jsonDecode
	enc := sjson.Module.Members["encode"].(*starlark.Builtin)
	// loads is lenient about text around the JSON: tool results often carry a line of words before it.
	loads := starlark.NewBuiltinWithSafety("json.loads", safe, func(th *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if len(args) == 1 && len(kwargs) == 0 {
			switch x := args[0].(type) {
			case *toolResult: // a tool's result that held JSON: already parsed
				return x.data, nil
			case *starlark.Dict, *starlark.List: // already data, e.g. an item of a parsed result
				return x, nil
			}
		}
		v, err := starlark.Call(th, dec, args, kwargs)
		if err == nil || len(args) != 1 {
			return v, err
		}
		s, ok := starlark.AsString(args[0])
		if !ok {
			return nil, err
		}
		if limitError(err) {
			return nil, err
		}
		if inner, ok := jsonInside(s); ok {
			v2, err2 := starlark.Call(th, dec, starlark.Tuple{starlark.String(inner)}, nil)
			if err2 == nil {
				return v2, nil
			}
			if limitError(err2) {
				return nil, err2
			}
		}
		return nil, errors.New("json.loads: this text is not JSON. Print the first 300 characters to see what the tool returned")
	})
	kept := map[int]starlark.Value{} // the middle values of chained comparisons (unchain.go)
	return starlark.StringDict{
		"__keep": starlark.NewBuiltinWithSafety("__keep", safe, func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
			if len(args) != 2 {
				return nil, errors.New("__keep is not for scripts to call")
			}
			k, err := starlark.AsInt32(args[0])
			if err != nil {
				return nil, errors.New("__keep is not for scripts to call")
			}
			kept[k] = args[1]
			return args[1], nil
		}),
		"__kept": starlark.NewBuiltinWithSafety("__kept", safe, func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
			if len(args) == 1 {
				if k, err := starlark.AsInt32(args[0]); err == nil && kept[k] != nil {
					return kept[k], nil
				}
			}
			return nil, errors.New("__kept is not for scripts to call")
		}),
		"__name__": starlark.String("__main__"),
		"__fmt":    fmtBuiltin,
		"json": &starlarkstruct.Module{Name: "json", Members: starlark.StringDict{
			"loads": loads, "decode": loads, "dumps": enc, "encode": enc,
		}},
		"sum": starlark.NewBuiltinWithSafety("sum", safe, func(th *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var it starlark.Iterable
			var total starlark.Value = starlark.MakeInt(0)
			if err := starlark.UnpackPositionalArgs("sum", args, kwargs, 1, &it, &total); err != nil {
				return nil, err
			}
			iter, err := starlark.SafeIterate(th, it)
			if err != nil {
				return nil, err
			}
			defer iter.Done()
			var x starlark.Value
			for iter.Next(&x) {
				if total, err = starlark.SafeBinary(th, syntax.PLUS, total, x); err != nil {
					return nil, err
				}
			}
			return total, iter.Err()
		}),
		"round": starlark.NewBuiltinWithSafety("round", safe, func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var x starlark.Value
			n := 0
			if err := starlark.UnpackPositionalArgs("round", args, kwargs, 1, &x, &n); err != nil {
				return nil, err
			}
			f, ok := starlark.AsFloat(x)
			if !ok {
				return nil, fmt.Errorf("round: got %s, want a number", x.Type())
			}
			if n < -15 || n > 15 {
				return nil, errors.New("round: too many digits")
			}
			p := math.Pow(10, float64(n))
			r := math.RoundToEven(f*p) / p
			if len(args) == 1 && math.Abs(r) < 1e15 {
				return starlark.MakeInt64(int64(r)), nil
			}
			return starlark.Float(r), nil
		}),
		"isinstance": starlark.NewBuiltinWithSafety("isinstance", safe, func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var x, t starlark.Value
			if err := starlark.UnpackPositionalArgs("isinstance", args, kwargs, 2, &x, &t); err != nil {
				return nil, err
			}
			want := []starlark.Value{t}
			if tup, ok := t.(starlark.Tuple); ok {
				want = tup
			}
			is := []string{x.Type()}
			if r, ok := x.(*toolResult); ok { // what its data is; "is it text?" is asked to tell the two apart
				is = []string{r.data.Type()}
			}
			for _, w := range want {
				if b, ok := w.(*starlark.Builtin); ok && slices.Contains(is, typeNames[b.Name()]) {
					return starlark.True, nil
				}
			}
			return starlark.False, nil
		}),
	}
}

var jsonDecode = sjson.Module.Members["decode"].(*starlark.Builtin)

var typeNames = map[string]string{"str": "string", "int": "int", "float": "float", "bool": "bool", "list": "list", "dict": "dict", "tuple": "tuple", "set": "set"}

// limitError: the script passed its step or memory limit (the interpreter's own wording).
func limitError(err error) bool {
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "too many steps") || strings.Contains(low, "alloc") || strings.Contains(low, "cancel")
}

// jsonInside finds the JSON object or array inside text that has words around it.
func jsonInside(s string) (string, bool) {
	a := strings.IndexAny(s, "{[")
	if a < 0 {
		return "", false
	}
	close := byte('}')
	if s[a] == '[' {
		close = ']'
	}
	b := strings.LastIndexByte(s, close)
	if b <= a {
		return "", false
	}
	return s[a : b+1], true
}

// explain turns an interpreter error into one a model can act on: the line, what went wrong, and what
// to write instead for the Python habits this language does not have.
func explain(err error, src string, tools []Tool) string {
	msg, line := err.Error(), 0
	var se syntax.Error
	var rl resolve.ErrorList
	var ee *starlark.EvalError
	switch {
	case errors.As(err, &se):
		msg, line = se.Msg, int(se.Pos.Line)
	case errors.As(err, &rl) && len(rl) > 0:
		msg, line = rl[0].Msg, int(rl[0].Pos.Line)
	case errors.As(err, &ee):
		msg = ee.Msg
		for i := len(ee.CallStack) - 1; i >= 0; i-- {
			if p := ee.CallStack[i].Pos; p.Filename() == "script" && p.Line > 0 {
				line = int(p.Line)
				break
			}
		}
	}
	text := ""
	if lines := strings.Split(src, "\n"); line >= 1 && line <= len(lines) {
		text = strings.TrimSpace(lines[line-1])
	}
	out := "Error"
	if line > 0 {
		out += fmt.Sprintf(" on line %d", line)
	}
	out += ": " + clip(msg, 600)
	if text != "" && len(text) <= 200 {
		out += "\n    " + text
	}
	low := strings.ToLower(msg)
	switch {
	case hasWord(text, "try") || hasWord(text, "except") || hasWord(text, "finally") || hasWord(text, "raise"):
		out += "\nThere is no try/except here. Check a result with if instead: a failed tool call returns text that starts with \"Error\"."
	case hasWord(text, "class") || hasWord(text, "with") || hasWord(text, "global") || hasWord(text, "yield") || hasWord(text, "async") || hasWord(text, "await"):
		out += "\nThis is a small subset of Python: no class, with, global, yield or async. Use plain functions, loops, lists and dicts."
	case strings.HasPrefix(low, "undefined:"):
		out += "\nOnly these exist: the tool functions (" + toolNames(tools) + "), json.loads, json.dumps, and the basic built-ins (len, str, int, sorted, range, print and so on). There are no modules to import and no files."
	case strings.Contains(low, "too many steps"):
		out = errTooLong
	case strings.Contains(low, "alloc"):
		out = errTooBig
	}
	return out
}

func hasWord(line, w string) bool {
	for _, f := range strings.FieldsFunc(line, func(r rune) bool {
		return !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) {
		if f == w {
			return true
		}
	}
	return false
}

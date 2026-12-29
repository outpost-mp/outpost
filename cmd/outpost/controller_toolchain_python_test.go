package main

import "testing"

func TestBarePythonBecomesPython3(t *testing.T) {
	h := &Hello{OS: "linux", Tools: []ToolInfo{{Name: "python", Cmd: "python3"}}}
	if nodePython3(h) != "python3" {
		t.Fatal("a Linux node with python3 should be recognised")
	}
	if nodePython3(&Hello{OS: "windows", Tools: h.Tools}) != "" || nodePython3(&Hello{OS: "linux", Tools: []ToolInfo{{Name: "python", Cmd: "python"}}}) != "" || nodePython3(nil) != "" {
		t.Fatal("Windows, a node whose Python is called python, and an unknown node keep commands as written")
	}
	for in, want := range map[string]string{
		"python -m unittest":                          "python3 -m unittest",
		"cd src && python -m pytest -q":               "cd src && python3 -m pytest -q",
		"PYTHONPATH=. python test_greet.py; python x": "PYTHONPATH=. python3 test_greet.py; python3 x",
		"python3 -m unittest":                         "python3 -m unittest",
		".venv/bin/python -m pytest":                  ".venv/bin/python -m pytest",
		`python -c "x=1; python = 2"; python y`:       `python3 -c "x=1; python = 2"; python3 y`,
		"echo python":                                 "echo python",
		"python-config --x":                           "python-config --x",
		"pythonx":                                     "pythonx",
	} {
		if got := namePython(in, "python3"); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
}

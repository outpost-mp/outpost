package main

// What runs inside the seal of one account's app (`outpost sealed-box`, started by sealed_run.go). In there is no
// network but the box's own loopback, so this passes connections on over the sockets the controller made:
//
//	127.0.0.1:sealedAPIPort  -> api.sock   the controller's models and MCP server
//	127.0.0.1:sealedNetPort  -> net.sock   the public internet, through the controller's checks
//	web.sock -> 127.0.0.1:WebPort          the app's web page, for the controller
//
// The last one goes the other way, and still this side dials: the controller never opens a path that a program in the
// box could have replaced with a link to somewhere else. A few connections always wait at the controller, which
// takes one for each request.
//
// It runs as the box's own account and is trusted no more than the app itself.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"outpost/internal/store"
)

const (
	sealedAPIPort  = 19001
	sealedNetPort  = 19002
	sealedSockets  = "/run/outpost" // the box folder, as seen inside
	sealedWebWaits = 8              // connections kept waiting at the controller
	sealedAloneFor = 10 * time.Minute
)

// sealedProxy is what an app is told to use for the internet.
var sealedProxy = "http://127.0.0.1:" + strconv.Itoa(sealedNetPort)

// sealedLaunch is what the controller tells the box to run (GET /start on api.sock): secrets stay out of the unit,
// whose properties every account of the machine can read.
type sealedLaunch struct {
	Name    string       `json:"name"`
	Args    []string     `json:"args"`
	Env     []string     `json:"env"`
	Dir     string       `json:"dir"`
	WebPort int          `json:"web_port"` // where the app serves its page
	Merge   *sealedMerge `json:"merge,omitempty"`
}

// sealedMerge puts Outpost's settings into an app's own settings file before it starts.
type sealedMerge struct {
	File string         `json:"file"`
	Set  map[string]any `json:"set"` // by their place in the file ("gateway.auth"); what was there is replaced
	New  map[string]any `json:"new"` // only for a file that is not there yet: the person may change these
}

const sealedMergeMax = 4 << 20

func (m *sealedMerge) apply() error {
	cfg := map[string]any{}
	put := func(at map[string]any) {
		for place, v := range at {
			p := strings.Split(place, ".")
			jsonObj(cfg, p[:len(p)-1]...)[p[len(p)-1]] = v
		}
	}
	fi, err := os.Lstat(m.File)
	var b []byte
	if err == nil && fi.Mode().IsRegular() && fi.Size() <= sealedMergeMax { // the app can put anything there, a pipe or a folder too
		b, err = os.ReadFile(m.File)
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		put(m.New)
	case err != nil:
		return err
	case json.Unmarshal(b, &cfg) != nil || cfg == nil:
		// The app may read more than plain JSON, this does not. Its owner cannot get at the file while it does not start.
		_ = os.RemoveAll(m.File + ".unreadable") // a folder of that name would be in the way
		if err := os.Rename(m.File, m.File+".unreadable"); err != nil {
			return err
		}
		log.Printf("%s is not plain JSON: moved to %s.unreadable and started afresh", m.File, m.File)
		cfg = map[string]any{}
		put(m.New)
	}
	put(m.Set)
	if b, err = json.MarshalIndent(cfg, "", "  "); err != nil {
		return err
	}
	return store.WriteFileAtomic(m.File, append(b, '\n'), 0o600)
}

func runSealedBox(uid string) error {
	log.SetFlags(0)
	if err := sealedBecome(uid); err != nil {
		return err
	}
	launch, err := sealedAskStart(filepath.Join(sealedSockets, "api.sock"))
	if err != nil {
		return err
	}
	if launch.Merge != nil {
		if err := launch.Merge.apply(); err != nil {
			return fmt.Errorf("write its settings: %w", err)
		}
	}
	for port, sock := range map[int]string{sealedAPIPort: "api.sock", sealedNetPort: "net.sock"} {
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return err
		}
		go sealedPassOn(ln, filepath.Join(sealedSockets, sock))
	}
	for range sealedWebWaits {
		go sealedServeWeb(filepath.Join(sealedSockets, "web.sock"), "127.0.0.1:"+strconv.Itoa(launch.WebPort))
	}
	cmd := exec.Command(launch.Args[0], launch.Args[1:]...)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = launch.Env, launch.Dir, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start "+launch.Name+": %w", err)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
	go func() {
		sealedAlone(filepath.Join(sealedSockets, "api.sock"), sealedAloneFor)
		log.Print("Outpost's controller is gone, so " + launch.Name + " stops")
		stop <- syscall.SIGTERM
		time.Sleep(30 * time.Second)
		_ = cmd.Process.Kill()
	}()
	go func() {
		for s := range stop {
			_ = cmd.Process.Signal(s)
		}
	}()
	err = cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return fmt.Errorf(launch.Name+" ended: %v", ee)
	}
	if err == nil {
		log.Print(launch.Name + " ended")
	}
	return err
}

func sealedAskStart(sock string) (*sealedLaunch, error) {
	cl := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	var last error
	for range 30 {
		res, err := cl.Get("http://outpost/start")
		if err == nil {
			var l sealedLaunch
			err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&l)
			res.Body.Close()
			if err == nil && res.StatusCode == 200 && len(l.Args) > 0 {
				return &l, nil
			}
			if err == nil {
				err = fmt.Errorf("the controller answered with HTTP %d", res.StatusCode)
			}
		}
		last = err
		time.Sleep(time.Second)
	}
	return nil, fmt.Errorf("the controller does not answer: %w", last)
}

// sealedPassOn hands every connection to ln on to the socket.
func sealedPassOn(ln net.Listener, sock string) {
	for {
		in, err := ln.Accept()
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go func() {
			out, err := net.DialTimeout("unix", sock, 10*time.Second)
			if err != nil {
				in.Close()
				return
			}
			joinConns(in, out)
		}()
	}
}

// sealedAlone returns when nobody has listened at the controller's socket for a while: the controller was stopped or removed.
func sealedAlone(sock string, wait time.Duration) {
	for last := time.Now(); time.Since(last) < wait; time.Sleep(wait / 20) {
		if conn, err := net.DialTimeout("unix", sock, 10*time.Second); err == nil {
			conn.Close()
			last = time.Now()
		}
	}
}

// sealedServeWeb keeps one connection waiting at the controller and answers it from addr once something comes over it.
func sealedServeWeb(sock, addr string) {
	first := make([]byte, 32<<10)
	for {
		up, err := net.DialTimeout("unix", sock, 10*time.Second)
		if err != nil {
			time.Sleep(time.Second) // the controller restarts
			continue
		}
		n, err := up.Read(first)
		if err != nil {
			up.Close()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		head := bytes.Clone(first[:n])
		go func() {
			web, err := net.DialTimeout("tcp", addr, 10*time.Second)
			if err != nil {
				up.Close()
				return
			}
			if _, err := web.Write(head); err != nil {
				up.Close()
				web.Close()
				return
			}
			joinConns(up, web)
		}()
	}
}

// joinConns passes bytes both ways until both directions have ended or one failed, then closes both.
func joinConns(a, b net.Conn) {
	done := make(chan error, 2)
	pass := func(to, from net.Conn) {
		_, err := io.Copy(to, from)
		if h, ok := to.(interface{ CloseWrite() error }); ok && err == nil {
			err = h.CloseWrite()
		}
		done <- err
	}
	go pass(a, b)
	go pass(b, a)
	if err := <-done; err == nil {
		<-done
	}
	a.Close()
	b.Close()
}

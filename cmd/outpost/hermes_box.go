package main

// What runs inside the seal of one account's Hermes (`outpost hermes-box`, started by hermes_run.go). In there is no
// network but the box's own loopback, so this passes connections on over the sockets the controller made:
//
//	127.0.0.1:hermesAPIPort  -> api.sock   the controller's models and MCP server
//	127.0.0.1:hermesNetPort  -> net.sock   the public internet, through the controller's checks
//	web.sock -> 127.0.0.1:hermesWebPort    Hermes's web page, for the controller
//
// The last one goes the other way, and still this side dials: the controller never opens a path that a program in the
// box could have replaced with a link to somewhere else. A few connections always wait at the controller, which
// takes one for each request.
//
// It runs as the box's own account and is trusted no more than Hermes itself.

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
	"syscall"
	"time"
)

const (
	hermesAPIPort  = 19001
	hermesNetPort  = 19002
	hermesWebPort  = 9120
	hermesSockets  = "/run/outpost" // the box folder, as seen inside
	hermesWebWaits = 8              // connections kept waiting at the controller
	hermesAloneFor = 10 * time.Minute
)

// hermesLaunch is what the controller tells the box to run (GET /start on api.sock): secrets stay out of the unit,
// whose properties every account of the machine can read.
type hermesLaunch struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
}

func runHermesBox(uid string) error {
	log.SetFlags(0)
	if err := hermesBecome(uid); err != nil {
		return err
	}
	launch, err := hermesAskStart(filepath.Join(hermesSockets, "api.sock"))
	if err != nil {
		return err
	}
	for port, sock := range map[int]string{hermesAPIPort: "api.sock", hermesNetPort: "net.sock"} {
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return err
		}
		go hermesPassOn(ln, filepath.Join(hermesSockets, sock))
	}
	for range hermesWebWaits {
		go hermesServeWeb(filepath.Join(hermesSockets, "web.sock"), "127.0.0.1:"+strconv.Itoa(hermesWebPort))
	}
	cmd := exec.Command(launch.Args[0], launch.Args[1:]...)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = launch.Env, launch.Dir, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Hermes: %w", err)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
	go func() {
		hermesAlone(filepath.Join(hermesSockets, "api.sock"), hermesAloneFor)
		log.Print("Outpost's controller is gone, so Hermes stops")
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
		return fmt.Errorf("Hermes ended: %v", ee)
	}
	if err == nil {
		log.Print("Hermes ended")
	}
	return err
}

func hermesAskStart(sock string) (*hermesLaunch, error) {
	cl := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	var last error
	for range 30 {
		res, err := cl.Get("http://outpost/start")
		if err == nil {
			var l hermesLaunch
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

// hermesPassOn hands every connection to ln on to the socket.
func hermesPassOn(ln net.Listener, sock string) {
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

// hermesAlone returns when nobody has listened at the controller's socket for a while: the controller was stopped or removed.
func hermesAlone(sock string, wait time.Duration) {
	for last := time.Now(); time.Since(last) < wait; time.Sleep(wait / 20) {
		if conn, err := net.DialTimeout("unix", sock, 10*time.Second); err == nil {
			conn.Close()
			last = time.Now()
		}
	}
}

// hermesServeWeb keeps one connection waiting at the controller and answers it from addr once something comes over it.
func hermesServeWeb(sock, addr string) {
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

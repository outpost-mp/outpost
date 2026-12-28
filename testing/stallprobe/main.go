// Command stallprobe notes when this machine stands still: throwaway, for the lab's Windows run of issue 1124.
package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

var mu sync.Mutex
var worst = map[string]time.Duration{}
var count = map[string]int{}

func watch(name string, every time.Duration, do func() error) {
	for {
		began := time.Now()
		err := do()
		took := time.Since(began)
		mu.Lock()
		worst[name] = max(worst[name], took)
		count[name]++
		if took > time.Second || err != nil {
			fmt.Printf("%s %s took %s %v\n", began.Format("15:04:05.0"), name, took.Round(time.Millisecond), err)
		}
		mu.Unlock()
		time.Sleep(every)
	}
}

func main() {
	fmt.Println("processors", runtime.NumCPU())
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	addr := srv.Listener.Addr().String()
	dir, _ := os.MkdirTemp("", "stall")
	defer os.RemoveAll(dir)
	go watch("sleep of 5 ms", 0, func() error { time.Sleep(5 * time.Millisecond); return nil })
	go watch("tcp connect", 200*time.Millisecond, func() error {
		c, err := net.DialTimeout("tcp", addr, time.Minute)
		if err == nil {
			c.Close()
		}
		return err
	})
	go watch("tls handshake", 200*time.Millisecond, func() error {
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Minute}, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
		if err == nil {
			c.Close()
		}
		return err
	})
	go watch("save a file", 200*time.Millisecond, func() error {
		p := filepath.Join(dir, "a")
		f, err := os.Create(p)
		if err != nil {
			return err
		}
		f.Write([]byte("x"))
		f.Sync()
		f.Close()
		return os.Rename(p, p+".b")
	})
	io.Copy(io.Discard, os.Stdin) // ends with its input
	mu.Lock()
	for k, v := range worst {
		fmt.Printf("worst %s: %s in %d\n", k, v, count[k])
	}
}

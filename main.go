// SmartClash's local Web host. The Windows desktop owns this same host.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"

	"smartclash.app/smartclash"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web/*
var assets embed.FS

func main() {
	port := 17930
	if value := os.Getenv("SMARTCLASH_PORT"); value != "" {
		port, _ = strconv.Atoi(value)
	}
	flag.IntVar(&port, "port", port, "local web port")
	desktop := flag.Bool("desktop", false, "exit on parent EOF")
	home := os.Getenv("SMARTCLASH_HOME")
	if home == "" {
		home = smartclash.DefaultDir()
	}
	flag.StringVar(&home, "data", home, "local data directory")
	flag.Parse()
	if port < 1024 || port > 65535 || home == "" {
		log.Fatal("端口或配置目录无效")
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	ln, e := net.Listen("tcp4", addr)
	if e != nil {
		log.Fatal("本机 Web 端口已占用")
	}
	defer ln.Close()
	svc := smartclash.Join(home, 17890)
	defer svc.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *desktop {
		go func() { io.Copy(io.Discard, os.Stdin); cancel() }()
	}
	server := http.Server{Handler: handler(addr, svc), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10}
	go func() {
		if err := server.Serve(ln); err != http.ErrServerClosed {
			cancel()
		}
	}()
	fmt.Println("SmartClash  http://" + addr + "/")
	<-ctx.Done()
	deadline, done := context.WithTimeout(context.Background(), 8*time.Second)
	defer done()
	_ = server.Shutdown(deadline)
}
func handler(addr string, s *smartclash.Shared) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		origin := r.Header.Get("Origin")
		if (r.Host != addr && r.Host != strings.Replace(addr, "127.0.0.1", "localhost", 1)) || (origin != "" && origin != "http://"+r.Host) || r.Header.Get("Sec-Fetch-Site") == "cross-site" && r.URL.Path != "/" {
			http.Error(w, "仅支持本机访问", 403)
			return
		}
		if r.URL.Path == "/api/smartclash" {
			if r.Header.Get("X-Orbit") != "1" {
				http.Error(w, "仅支持本机请求", 403)
				return
			}
			s.ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "method", 405)
			return
		}
		switch r.URL.Path {
		case "/ready":
			fmt.Fprint(w, "smartclash-v1")
		case "/desktop-status":
			running, p := s.Status()
			h.Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"running": running, "port": p})
		case "/":
			http.ServeFileFS(w, r, assets, "web/index.html")
		case "/smartclash.js", "/smartclash.css", "/mark.svg":
			http.ServeFileFS(w, r, assets, "web"+r.URL.Path)
		default:
			http.NotFound(w, r)
		}
	})
}

// Calen Web: the Calen calendar in a browser. See README.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sionirvine/calen/web/internal/server"
	"github.com/sionirvine/calen/web/internal/store"
	"github.com/sionirvine/calen/web/static"
)

// version is set when a release is built.
var version = "dev"

const usage = `Usage: calen-web <command>

  serve           run the server
  hash-password   read a password from standard input and print its hash
  healthcheck     exit with 0 if the server is running well

Settings (environment variables):
  CALEN_BASE_URL       public address, e.g. https://calen.example.com (required)
  CALEN_LISTEN         address to listen on (default :8080)
  CALEN_DATA           folder for the database (default /data)
  CALEN_PASSWORD_FILE  output of hash-password (default /run/secrets/calen_password)
  CALEN_KEY_FILE       at least 32 random characters that encrypt saved
                       passwords (default /run/secrets/calen_key)
`

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func main() {
	cmd := ""
	if len(os.Args) == 2 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "hash-password":
		err = hashPassword()
	case "healthcheck":
		err = healthcheck()
	case "version", "--version":
		fmt.Println(version)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "calen-web:", err)
		os.Exit(1)
	}
}

func hashPassword() error {
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	if err != nil {
		return err
	}
	h, err := server.HashPassword(strings.TrimRight(string(b), "\r\n"))
	if err != nil {
		return err
	}
	fmt.Println(h)
	return nil
}

func healthcheck() error {
	_, port, err := net.SplitHostPort(env("CALEN_LISTEN", ":8080"))
	if err != nil {
		return err
	}
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}

func serve() error {
	base := strings.TrimRight(os.Getenv("CALEN_BASE_URL"), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Path != "" || u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("set CALEN_BASE_URL to the public address, e.g. https://calen.example.com")
	}
	if h := u.Hostname(); u.Scheme == "http" && h != "localhost" && h != "127.0.0.1" {
		return errors.New("CALEN_BASE_URL must start with https:// (http is only for localhost)")
	}
	hash, err := os.ReadFile(env("CALEN_PASSWORD_FILE", "/run/secrets/calen_password"))
	if err != nil {
		return fmt.Errorf("reading the password hash: %w", err)
	}
	key, err := os.ReadFile(env("CALEN_KEY_FILE", "/run/secrets/calen_key"))
	if err != nil {
		return fmt.Errorf("reading the secret key: %w", err)
	}
	if key = []byte(strings.TrimSpace(string(key))); len(key) < 32 {
		return errors.New("the secret key needs at least 32 characters")
	}
	dir := env("CALEN_DATA", "/data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(dir, "calen.db"), key)
	if err != nil {
		return err
	}
	defer st.Close()

	srv, err := server.New(server.Config{BaseURL: base, PasswordHash: string(hash), Version: version, Static: static.Files}, st)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hs := &http.Server{Addr: env("CALEN_LISTEN", ":8080"), Handler: srv, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	ln, err := net.Listen("tcp", hs.Addr)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		srv.Run(ctx) // also ends live-update streams, so Shutdown can finish
		close(done)
	}()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		hs.Shutdown(c)
	}()
	slog.Info("Calen Web is running", "version", version, "address", base, "listen", ln.Addr().String())
	if err := hs.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}

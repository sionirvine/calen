// Calen Web: the Calen calendar in a browser. See README.md.
package main

import (
	"context"
	"errors"
	"fmt"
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

	"github.com/sionirvine/calen/web/internal/mail"
	"github.com/sionirvine/calen/web/internal/server"
	"github.com/sionirvine/calen/web/internal/store"
	"github.com/sionirvine/calen/web/static"
)

// version is set when a release is built.
var version = "dev"

const usage = `Usage: calen-web <command>

  serve           run the server
  test-email      send a test message to the first address in CALEN_EMAILS
  healthcheck     exit with 0 if the server is running well

Settings (environment variables):
  CALEN_BASE_URL    public address, e.g. https://calen.example.com (required)
  CALEN_EMAILS      addresses that may sign in, separated by commas (required)
  CALEN_LISTEN      address to listen on (default :8080)
  CALEN_DATA        folder for the database (default /data)
  CALEN_KEY_FILE    at least 32 random characters that encrypt saved
                    passwords (default /run/secrets/calen_key)

Mail server for the sign-in codes:
  CALEN_SMTP_HOST   server name (required)
  CALEN_SMTP_PORT   465 for TLS, otherwise STARTTLS is used (default 587)
  CALEN_SMTP_USER   login name; leave out if the server needs none
  CALEN_SMTP_PASSWORD_FILE  (default /run/secrets/calen_smtp_password)
  CALEN_SMTP_FROM   sender (default CALEN_SMTP_USER)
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
	case "test-email":
		err = testEmail()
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

func mailer() (mail.Config, error) {
	c := mail.Config{Host: os.Getenv("CALEN_SMTP_HOST"), Port: env("CALEN_SMTP_PORT", "587"), User: os.Getenv("CALEN_SMTP_USER")}
	c.From = env("CALEN_SMTP_FROM", c.User)
	if u, err := url.Parse(os.Getenv("CALEN_BASE_URL")); err == nil {
		c.Helo = u.Hostname()
	}
	if c.User != "" {
		b, err := os.ReadFile(env("CALEN_SMTP_PASSWORD_FILE", "/run/secrets/calen_smtp_password"))
		if err != nil {
			return c, fmt.Errorf("reading the SMTP password: %w", err)
		}
		c.Password = strings.TrimRight(string(b), "\r\n")
	}
	if err := c.Check(); err != nil {
		return c, fmt.Errorf("%w (see CALEN_SMTP_… in README.md)", err)
	}
	return c, nil
}

func testEmail() error {
	emails, err := server.ParseEmails(os.Getenv("CALEN_EMAILS"))
	if err != nil {
		return fmt.Errorf("CALEN_EMAILS: %w", err)
	}
	m, err := mailer()
	if err != nil {
		return err
	}
	if err := m.Send(emails[0], "Test message from Calen", "Calen can send you sign-in codes.\n"); err != nil {
		return err
	}
	fmt.Println("Sent a test message to", emails[0])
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
	emails, err := server.ParseEmails(os.Getenv("CALEN_EMAILS"))
	if err != nil {
		return fmt.Errorf("CALEN_EMAILS: %w", err)
	}
	smtp, err := mailer()
	if err != nil {
		return err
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

	srv, err := server.New(server.Config{BaseURL: base, Emails: emails, Mail: smtp.Send, Version: version, Static: static.Files}, st)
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

package mail

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
)

type fake struct {
	starttls  bool
	auth      string // methods offered once encrypted
	encrypted bool   // when the message arrived
	user      string
	msg       string
	to        string
}

// serve speaks just enough SMTP for one message.
func (f *fake) serve(c net.Conn, cert *tls.Config) {
	defer c.Close()
	r := bufio.NewReader(c)
	say := func(s string) { fmt.Fprint(c, s+"\r\n") }
	line := func() string { s, _ := r.ReadString('\n'); return strings.TrimRight(s, "\r\n") }
	b64 := func(s string) string { b, _ := base64.StdEncoding.DecodeString(s); return string(b) }
	say("220 test")
	for {
		s := line()
		verb, rest, _ := strings.Cut(s, " ")
		switch strings.ToUpper(verb) {
		case "EHLO":
			if f.starttls && !f.encrypted {
				say("250-test\r\n250 STARTTLS")
			} else {
				say("250-test\r\n250 AUTH " + f.auth)
			}
		case "STARTTLS":
			say("220 go")
			t := tls.Server(c, cert)
			if t.Handshake() != nil {
				return
			}
			c, r, f.encrypted = t, bufio.NewReader(t), true
		case "AUTH":
			if strings.HasPrefix(rest, "PLAIN ") {
				f.user = strings.ReplaceAll(b64(rest[6:]), "\x00", "|")
			} else {
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				u := b64(line())
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				f.user = "|" + u + "|" + b64(line())
			}
			say("235 ok")
		case "MAIL":
			say("250 ok")
		case "RCPT":
			f.to = rest
			say("250 ok")
		case "DATA":
			say("354 go")
			for l := line(); l != "."; l = line() {
				f.msg += l + "\n"
			}
			say("250 ok")
		case "QUIT", "":
			say("221 bye")
			return
		}
	}
}

func send(t *testing.T, f *fake, host, port string) error {
	t.Helper()
	web := httptest.NewUnstartedServer(nil) // for its certificate, valid for example.com
	web.StartTLS()
	defer web.Close()
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { f.serve(b, web.TLS); close(done) }()
	roots := x509.NewCertPool()
	roots.AddCert(web.Certificate())
	cfg := Config{Host: host, Port: port, User: "me@example.com", Password: "pw", From: "Calen <me@example.com>", Helo: "calen.example.com",
		tls:  &tls.Config{ServerName: "example.com", RootCAs: roots},
		dial: func(string) (net.Conn, error) { return a, nil }}
	err := cfg.Send("you@example.com", "1234567 is your code", "Hello\n\n1234567\n")
	a.Close()
	<-done
	return err
}

func TestSend(t *testing.T) {
	for _, auth := range []string{"LOGIN PLAIN", "LOGIN"} {
		f := &fake{starttls: true, auth: auth}
		if err := send(t, f, "example.com", "587"); err != nil {
			t.Fatal(auth, err)
		}
		if !f.encrypted || f.user != "|me@example.com|pw" || !strings.Contains(f.to, "<you@example.com>") {
			t.Errorf("%s: %+v", auth, f)
		}
		for _, want := range []string{"Subject: 1234567 is your code\n", "To: <you@example.com>\n", "From: \"Calen\" <me@example.com>\n", "\n\nHello\n\n1234567\n"} {
			if !strings.Contains(f.msg, want) {
				t.Errorf("%q is missing in\n%s", want, f.msg)
			}
		}
	}
}

func TestRefusesUnencrypted(t *testing.T) {
	f := &fake{auth: "PLAIN"}
	if err := send(t, f, "example.com", "587"); err == nil || f.user != "" || f.msg != "" {
		t.Errorf("sent without encryption: %v %+v", err, f)
	}
}

func TestCheck(t *testing.T) {
	good := Config{Host: "h", Port: "587", User: "u", Password: "p", From: "a@example.com"}
	if err := good.Check(); err != nil {
		t.Error(err)
	}
	for _, change := range []func(*Config){func(c *Config) { c.Host = "" }, func(c *Config) { c.From = "u" }, func(c *Config) { c.Password = "" }} {
		c := good
		change(&c)
		if c.Check() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	if err := good.Send("a@example.com", "x\r\nBcc: b@example.com", ""); err == nil {
		t.Error("line break in the subject")
	}
}

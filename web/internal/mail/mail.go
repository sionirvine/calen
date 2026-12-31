// Package mail sends the short plain-text messages with sign-in codes.
package mail

import (
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

type Config struct {
	Host, Port     string // port 465 = TLS from the start, others = STARTTLS
	User, Password string // no User = no login
	From           string // address, or "Name <address>"
	Helo           string // name this server gives itself

	// for tests
	tls  *tls.Config
	dial func(addr string) (net.Conn, error)
}

func isLocal(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// Check reports settings that can't work.
func (c Config) Check() error {
	if c.Host == "" {
		return errors.New("no SMTP server set")
	}
	if _, err := mail.ParseAddress(c.From); err != nil {
		return fmt.Errorf("the sender %q isn't an email address", c.From)
	}
	if c.User != "" && c.Password == "" {
		return errors.New("the SMTP password is empty")
	}
	return nil
}

// Send delivers one message. Subject and body must be plain ASCII. The
// connection is always encrypted, except to a server on this machine.
func (c Config) Send(to, subject, body string) error {
	from, err := mail.ParseAddress(c.From)
	if err != nil {
		return err
	}
	rcpt, err := mail.ParseAddress(to)
	if err != nil {
		return err
	}
	if strings.ContainsAny(subject, "\r\n") {
		return errors.New("line break in the subject")
	}
	tc := c.tls
	if tc == nil {
		tc = &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
	}
	addr := net.JoinHostPort(c.Host, c.Port)
	d := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if c.dial != nil {
		conn, err = c.dial(addr)
	} else if c.Port == "465" {
		conn, err = tls.DialWithDialer(d, "tcp", addr, tc)
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(45 * time.Second))
	s, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return err
	}
	if c.Helo != "" {
		if err := s.Hello(c.Helo); err != nil {
			return err
		}
	}
	if c.Port != "465" {
		if ok, _ := s.Extension("STARTTLS"); ok {
			if err := s.StartTLS(tc); err != nil {
				return err
			}
		} else if !isLocal(c.Host) {
			return errors.New("the SMTP server doesn't offer encryption (STARTTLS)")
		}
	}
	if c.User != "" {
		_, methods := s.Extension("AUTH")
		var a smtp.Auth = loginAuth{c.User, c.Password}
		if strings.Contains(" "+strings.ToUpper(methods)+" ", " PLAIN ") {
			a = smtp.PlainAuth("", c.User, c.Password, c.Host)
		}
		if err := s.Auth(a); err != nil {
			return fmt.Errorf("signing in to the SMTP server: %w", err)
		}
	}
	if err := s.Mail(from.Address); err != nil {
		return err
	}
	if err := s.Rcpt(rcpt.Address); err != nil {
		return err
	}
	w, err := s.Data()
	if err != nil {
		return err
	}
	_, domain, _ := strings.Cut(from.Address, "@")
	head := []string{
		"From: " + from.String(),
		"To: " + rcpt.String(),
		"Subject: " + subject,
		"Date: " + time.Now().UTC().Format(time.RFC1123Z),
		"Message-ID: <" + rand.Text() + "@" + domain + ">",
		"Auto-Submitted: auto-generated",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=us-ascii",
		"Content-Transfer-Encoding: 7bit",
	}
	msg := strings.Join(head, "\n") + "\n\n" + strings.TrimRight(body, "\n") + "\n"
	if _, err := w.Write([]byte(strings.ReplaceAll(msg, "\n", "\r\n"))); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	s.Quit() // the message is already accepted
	return nil
}

// loginAuth is AUTH LOGIN, which some servers offer instead of PLAIN.
type loginAuth struct{ user, password string }

func (a loginAuth) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if !s.TLS && !isLocal(s.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(q []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch p := strings.ToLower(string(q)); {
	case strings.HasPrefix(p, "user"):
		return []byte(a.user), nil
	case strings.HasPrefix(p, "pass"):
		return []byte(a.password), nil
	}
	return nil, errors.New("unexpected question from the SMTP server")
}

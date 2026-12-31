package images

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

// S3Config describes a bucket on AWS S3, Cloudflare R2, MinIO, Backblaze…
type S3Config struct {
	Endpoint    string `json:"endpoint"`
	Region      string `json:"region"`
	Bucket      string `json:"bucket"`
	AccessKeyID string `json:"accessKeyId"`
	Prefix      string `json:"prefix"`    // folder inside the bucket, e.g. "calen/"
	PublicURL   string `json:"publicUrl"` // CDN or custom domain; empty = the object URL
	PathStyle   bool   `json:"pathStyle"` // endpoint/bucket/key instead of bucket.endpoint/key
	PublicACL   bool   `json:"publicAcl"` // send x-amz-acl: public-read
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func mac(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// uriEncode is RFC 3986 encoding as Signature V4 wants it, keeping slashes.
func uriEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~/", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

type signInput struct {
	method, host, path, query string
	headers                   map[string]string // lower-case, without host
	payloadHash, amzDate      string
	region, keyID, secret     string
}

// sign returns the AWS Signature Version 4 Authorization header.
func sign(in signInput) string {
	names := []string{"host"}
	for k := range in.headers {
		names = append(names, k)
	}
	slices.Sort(names)
	var canon strings.Builder
	for _, k := range names {
		v := in.headers[k]
		if k == "host" {
			v = in.host
		}
		canon.WriteString(k + ":" + strings.TrimSpace(v) + "\n")
	}
	signed := strings.Join(names, ";")
	req := strings.Join([]string{in.method, in.path, in.query, canon.String(), signed, in.payloadHash}, "\n")
	scope := in.amzDate[:8] + "/" + in.region + "/s3/aws4_request"
	k := mac([]byte("AWS4"+in.secret), in.amzDate[:8])
	for _, s := range []string{in.region, "s3", "aws4_request"} {
		k = mac(k, s)
	}
	sig := hex.EncodeToString(mac(k, "AWS4-HMAC-SHA256\n"+in.amzDate+"\n"+scope+"\n"+sum([]byte(req))))
	return "AWS4-HMAC-SHA256 Credential=" + in.keyID + "/" + scope + ", SignedHeaders=" + signed + ", Signature=" + sig
}

func (c S3Config) folder() string {
	p := strings.TrimLeft(strings.TrimSpace(c.Prefix), "/")
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func (c S3Config) newKey(name string) string {
	var b [16]byte
	rand.Read(b[:])
	return c.folder() + time.Now().UTC().Format("2006/01") + "/" + hex.EncodeToString(b[:]) + strings.ToLower(path.Ext(name))
}

// target is where to send a PUT: its URL, host header and signed path.
func (c S3Config) target(key string) (string, string, string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(c.Endpoint), "/"))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return "", "", "", errors.New("the S3 endpoint must be an address like https://s3.eu-central-1.amazonaws.com")
	}
	bucket := strings.TrimSpace(c.Bucket)
	host, p := bucket+"."+u.Host, "/"+uriEncode(key)
	if c.PathStyle {
		host, p = u.Host, "/"+uriEncode(bucket)+p
	}
	return u.Scheme + "://" + host + p, host, p, nil
}

func (c S3Config) publicURL(key, objectURL string) string {
	if base := strings.TrimRight(strings.TrimSpace(c.PublicURL), "/"); base != "" {
		return base + "/" + uriEncode(key)
	}
	return objectURL
}

// Check reports what's missing before anything can be uploaded.
func (c S3Config) Check() error {
	if strings.TrimSpace(c.Endpoint) == "" || strings.TrimSpace(c.Bucket) == "" || strings.TrimSpace(c.AccessKeyID) == "" {
		return errors.New("endpoint, bucket and access key ID are required")
	}
	_, _, _, err := c.target("x")
	return err
}

func (c S3Config) put(ctx context.Context, secret, key string, f File) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	to, host, p, err := c.target(key)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f.Body); err != nil {
		return "", err
	}
	if _, err := f.Body.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	in := signInput{
		method: "PUT", host: host, path: p, payloadHash: hex.EncodeToString(h.Sum(nil)), amzDate: time.Now().UTC().Format("20060102T150405Z"),
		region: strings.TrimSpace(c.Region), keyID: strings.TrimSpace(c.AccessKeyID), secret: strings.TrimSpace(secret),
	}
	if in.region == "" {
		in.region = "us-east-1"
	}
	in.headers = map[string]string{"content-type": f.Mime, "x-amz-content-sha256": in.payloadHash, "x-amz-date": in.amzDate}
	if c.PublicACL {
		in.headers["x-amz-acl"] = "public-read"
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", to, io.NopCloser(f.Body))
	if err != nil {
		return "", err
	}
	req.ContentLength = f.Size
	for k, v := range in.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", sign(in))
	code, body, err := do(req)
	if err != nil {
		return "", err
	}
	if code/100 != 2 {
		tag := func(t string) string {
			_, a, _ := strings.Cut(string(body), "<"+t+">")
			a, _, _ = strings.Cut(a, "<")
			return a
		}
		return "", errors.New(strings.TrimSpace(fmt.Sprintf("S3 %d %s %s", code, tag("Code"), tag("Message"))))
	}
	return c.publicURL(key, to), nil
}

// Test uploads a tiny image and checks that anyone can open its link.
func (c S3Config) Test(ctx context.Context, secret string) (string, error) {
	m := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i := range 4 {
		m.Set(i%2, i/2, color.RGBA{0xe5, 0x48, 0x4d, 0xff})
	}
	var b bytes.Buffer
	png.Encode(&b, m)
	link, err := c.put(ctx, secret, c.folder()+"calen-connection-test.png", File{"t.png", "image/png", int64(b.Len()), bytes.NewReader(b.Bytes())})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
	if err == nil {
		var code int
		if code, _, err = do(req); err == nil && code/100 == 2 {
			return link, nil
		}
	}
	return "", fmt.Errorf("uploaded, but %s isn't publicly readable. Set a public URL, or allow public reads in the bucket policy", link)
}

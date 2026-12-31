package images

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

var pngHead = "\x89PNG\r\n\x1a\n"

func file(t *testing.T, name, body string) File {
	t.Helper()
	f, err := Open(name, int64(len(body)), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestOpenChecksContent(t *testing.T) {
	if f := file(t, `C:\pics\IMG 1.JPG`, pngHead+"x"); f.Name != "IMG 1.png" || f.Mime != "image/png" {
		t.Errorf("%+v", f)
	}
	if f := file(t, "a.heic", "\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"); f.Mime != "image/heic" {
		t.Errorf("%+v", f)
	}
	for _, bad := range []string{"", "<svg xmlns='http://www.w3.org/2000/svg'><script/></svg>", "<html>", "plain"} {
		if _, err := Open("a.png", int64(len(bad)), strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// "GET Object" example from the AWS Signature Version 4 documentation for S3.
func TestSignAWSExample(t *testing.T) {
	empty := sum(nil)
	got := sign(signInput{method: "GET", host: "examplebucket.s3.amazonaws.com", path: "/test.txt",
		headers:     map[string]string{"range": "bytes=0-9", "x-amz-content-sha256": empty, "x-amz-date": "20130524T000000Z"},
		payloadHash: empty, amzDate: "20130524T000000Z", region: "us-east-1", keyID: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"})
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got != want {
		t.Error(got)
	}
}

// PUT with ACL and content type, cross-checked against botocore (from the Rust tests).
func TestSignMatchesBotocore(t *testing.T) {
	h := sum([]byte("hello calen"))
	got := sign(signInput{method: "PUT", host: "pics.s3.eu-central-1.amazonaws.com", path: "/calen/2026/11/a%20b.jpg",
		headers:     map[string]string{"content-type": "image/jpeg", "x-amz-acl": "public-read", "x-amz-content-sha256": h, "x-amz-date": "20261118T093000Z"},
		payloadHash: h, amzDate: "20261118T093000Z", region: "eu-central-1", keyID: "AKIDEXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"})
	if !strings.HasSuffix(got, "Signature=c793fb16a66dc3609a79170009432ed4366c67ef4d67c337c75cfd94d6265cd4") {
		t.Error(got)
	}
}

func TestS3Targets(t *testing.T) {
	c := S3Config{Endpoint: "https://s3.eu-central-1.amazonaws.com/", Bucket: "pics"}
	u, host, p, err := c.target("calen/2026/11/a b.jpg")
	if err != nil || host != "pics.s3.eu-central-1.amazonaws.com" || p != "/calen/2026/11/a%20b.jpg" || u != "https://"+host+p {
		t.Error(u, host, p, err)
	}
	c = S3Config{Endpoint: "http://127.0.0.1:9000", Bucket: "pics", PathStyle: true, PublicURL: "https://img.example.com/", Prefix: "calen"}
	u, host, _, _ = c.target("x.png")
	if u != "http://127.0.0.1:9000/pics/x.png" || host != "127.0.0.1:9000" || c.publicURL("calen/x.png", u) != "https://img.example.com/calen/x.png" {
		t.Error(u, host)
	}
	if k := c.newKey("IMG.JPG"); !strings.HasPrefix(k, "calen/") || !strings.HasSuffix(k, ".jpg") {
		t.Error(k)
	}
}

func TestFelixUpload(t *testing.T) {
	var got string
	reply := `{"id":"p1","images":[{"id":"a","url":"https://img/i/a"},{"id":"b","url":"https://img/i/b"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer imk_1" || r.ContentLength <= 0 {
			http.Error(w, `{"error":"bad key"}`, 401)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		got = fmt.Sprint(r.FormValue("title"), r.FormValue("tags"), r.FormValue("public"))
		for _, h := range r.MultipartForm.File["file"] {
			f, _ := h.Open()
			b, _ := io.ReadAll(f)
			got += fmt.Sprint("|", h.Filename, len(b), h.Header.Get("Content-Type"))
		}
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	felixURL = srv.URL
	cfg := Config{Host: Felix, Key: "imk_1", Public: true}
	files := func() []File { return []File{file(t, "x.png", pngHead+"1"), file(t, "ü y.png", pngHead+"22")} }
	urls, err := Upload(context.Background(), cfg, files(), "Trip")
	if err != nil || len(urls) != 2 || urls[1] != "https://img/i/b" {
		t.Fatal(urls, err)
	}
	if got != "Tripcalentrue|x.png9image/png|ü y.png10image/png" {
		t.Error(got)
	}
	reply = `{"post":{"id":"p1","images":[{"id":"a","url":"https://img/i/a"}]}}`
	if urls, err := Upload(context.Background(), cfg, files(), "Trip"); err != nil || len(urls) != 1 {
		t.Error(urls, err)
	}
	cfg.Key = "nope"
	if _, err := Upload(context.Background(), cfg, files(), "Trip"); err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Error(err)
	}
}

func TestImgBBReplies(t *testing.T) {
	if u, err := parseImgBB(200, []byte(`{"data":{"url":"https://i.ibb.co/w/c.gif"},"success":true}`)); err != nil || u != "https://i.ibb.co/w/c.gif" {
		t.Error(u, err)
	}
	if _, err := parseImgBB(400, []byte(`{"error":{"message":"Invalid API v1 key."}}`)); err == nil || !strings.Contains(err.Error(), "Invalid API v1 key") {
		t.Error(err)
	}
}

func TestS3Upload(t *testing.T) {
	stored := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Write(stored[r.URL.Path])
			return
		}
		b, _ := io.ReadAll(r.Body)
		if sum(b) != r.Header.Get("X-Amz-Content-Sha256") {
			t.Error("payload hash doesn't match")
		}
		stored[r.URL.Path] = b
	}))
	defer srv.Close()
	c := S3Config{Endpoint: srv.URL, Bucket: "b", AccessKeyID: "id", PathStyle: true}
	urls, err := Upload(context.Background(), Config{Host: S3, Key: "s", S3: c}, []File{file(t, "x.png", pngHead+"1")}, "")
	if err != nil || len(urls) != 1 || !bytes.Equal(stored[strings.TrimPrefix(urls[0], srv.URL)], []byte(pngHead+"1")) {
		t.Fatal(urls, err)
	}
	if _, err := c.Test(context.Background(), "s"); err != nil {
		t.Error(err)
	}
}

// Real bucket: CALEN_TEST_S3=endpoint,bucket,key,secret (path style).
func TestLiveS3(t *testing.T) {
	v := strings.Split(os.Getenv("CALEN_TEST_S3"), ",")
	if len(v) != 4 {
		t.Skip("CALEN_TEST_S3 not set")
	}
	c := S3Config{Endpoint: v[0], Bucket: v[1], AccessKeyID: v[2], PathStyle: true}
	if _, err := c.put(context.Background(), v[3], "calen-test.png", file(t, "x.png", pngHead)); err != nil {
		t.Fatal(err)
	}
}

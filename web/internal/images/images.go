// Package images uploads event images to img.felixadr.com, ImgBB or any
// S3-compatible bucket. Port of crates/calen-images.
package images

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strings"
	"time"
)

// Host names the configured image host.
type Host string

const (
	Off   Host = "off"
	Felix Host = "felix"
	ImgBB Host = "imgbb"
	S3    Host = "s3"
)

// Config says where uploads go. Key is the API key or S3 secret; it is kept
// apart from the rest, in the encrypted store.
type Config struct {
	Host   Host     `json:"host"`
	Public bool     `json:"public"` // img.felixadr.com: readable without signing in
	S3     S3Config `json:"s3"`
	Key    string   `json:"-"`
}

// File is one image to upload.
type File struct {
	Name string // cleaned-up file name with a matching extension
	Mime string
	Size int64
	Body io.ReadSeeker
}

var client = &http.Client{Timeout: 5 * time.Minute}

// Endpoints, replaceable in tests.
var (
	felixURL = "https://img.felixadr.com/api/v1/posts"
	imgbbURL = "https://api.imgbb.com/1/upload"
)

var types = []struct{ mime, ext string }{
	{"image/jpeg", "jpg"}, {"image/png", "png"}, {"image/gif", "gif"}, {"image/webp", "webp"},
	{"image/heic", "heic"}, {"image/avif", "avif"}, {"image/bmp", "bmp"},
}

// Open checks that body really is an image (by content, not by name).
func Open(name string, size int64, body io.ReadSeeker) (File, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(body, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return File{}, fmt.Errorf("%s is empty or unreadable", name)
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return File{}, err
	}
	mime := sniff(head[:n])
	for _, t := range types {
		if t.mime != mime {
			continue
		}
		stem := strings.TrimSuffix(path.Base(strings.ReplaceAll(name, `\`, "/")), path.Ext(name))
		stem = strings.Map(func(r rune) rune {
			if r < 32 || strings.ContainsRune(`"/\`, r) {
				return -1
			}
			return r
		}, stem)
		if stem == "" || stem == "." {
			stem = "image"
		}
		return File{stem + "." + t.ext, mime, size, body}, nil
	}
	return File{}, fmt.Errorf("%s isn't an image Calen can attach", name)
}

func sniff(b []byte) string {
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		brands := string(b[8:min(len(b), 40)])
		switch {
		case strings.Contains(brands, "avif"), strings.Contains(brands, "avis"):
			return "image/avif"
		case strings.Contains(brands, "heic"), strings.Contains(brands, "heix"), strings.Contains(brands, "mif1"), strings.Contains(brands, "hevc"):
			return "image/heic"
		}
	}
	return http.DetectContentType(b)
}

// Upload stores the files and returns one public URL per file, in order.
func Upload(ctx context.Context, cfg Config, files []File, title string) ([]string, error) {
	if len(files) == 0 {
		return nil, errors.New("no images to upload")
	}
	if cfg.Host != Off && cfg.Host != "" && strings.TrimSpace(cfg.Key) == "" {
		return nil, errors.New("no key is saved for the image host. Set it in Image storage")
	}
	switch cfg.Host {
	case Felix:
		return uploadFelix(ctx, cfg, files, title)
	case ImgBB:
		return each(files, func(f File) (string, error) { return uploadImgBB(ctx, cfg.Key, f, title) })
	case S3:
		return each(files, func(f File) (string, error) { return cfg.S3.put(ctx, cfg.Key, cfg.S3.newKey(f.Name), f) })
	}
	return nil, errors.New("image uploads are off. Choose where to store images first")
}

func each(files []File, up func(File) (string, error)) ([]string, error) {
	var out []string
	for _, f := range files {
		u, err := up(f)
		if err != nil {
			return out, err // the ones that made it are still usable
		}
		out = append(out, u)
	}
	return out, nil
}

// postForm streams a multipart form with a known length, without holding the
// files in memory.
func postForm(ctx context.Context, to, bearer string, fields [][2]string, fileField string, files []File) (int, []byte, error) {
	var parts []io.Reader
	var length int64
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	flush := func() {
		b := bytes.Clone(buf.Bytes())
		buf.Reset()
		length += int64(len(b))
		parts = append(parts, bytes.NewReader(b))
	}
	for _, kv := range fields {
		w.WriteField(kv[0], kv[1])
	}
	for _, f := range files {
		w.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {multipart.FileContentDisposition(fileField, f.Name)},
			"Content-Type":        {f.Mime},
		})
		flush()
		length += f.Size
		parts = append(parts, f.Body)
	}
	w.Close()
	flush()

	req, err := http.NewRequestWithContext(ctx, "POST", to, io.MultiReader(parts...))
	if err != nil {
		return 0, nil, err
	}
	req.ContentLength = length
	req.Header.Set("Content-Type", w.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearer))
	}
	return do(req)
}

func do(req *http.Request) (int, []byte, error) {
	req.Header.Set("User-Agent", "Calen-Web")
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the address may contain an API key
		}
		return 0, nil, fmt.Errorf("can't reach the image host (%w)", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, err
}

func short(b []byte) string {
	r := []rune(strings.TrimSpace(string(b)))
	return string(r[:min(len(r), 160)])
}

type felixImages []struct {
	URL string `json:"url"`
}

func uploadFelix(ctx context.Context, cfg Config, files []File, title string) ([]string, error) {
	code, body, err := postForm(ctx, felixURL, cfg.Key,
		[][2]string{{"title", title}, {"tags", "calen"}, {"public", fmt.Sprint(cfg.Public)}}, "file", files)
	if err != nil {
		return nil, err
	}
	var r struct {
		Post struct {
			Images felixImages `json:"images"`
		} `json:"post"`
		Images felixImages     `json:"images"`
		Error  json.RawMessage `json:"error"`
	}
	bad := json.Unmarshal(body, &r)
	if code/100 != 2 {
		msg := strings.Trim(string(r.Error), `"`)
		if msg == "" {
			msg = short(body)
		}
		return nil, fmt.Errorf("img.felixadr.com refused the upload (%d): %s", code, msg)
	}
	imgs := append(r.Images, r.Post.Images...)
	if bad != nil || len(imgs) == 0 {
		return nil, errors.New("img.felixadr.com sent an unexpected reply")
	}
	return links(imgs)
}

func links(imgs felixImages) ([]string, error) {
	var out []string
	for _, i := range imgs {
		u, err := url.Parse(i.URL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" {
			return nil, errors.New("the image host returned an invalid link")
		}
		out = append(out, i.URL)
	}
	return out, nil
}

func uploadImgBB(ctx context.Context, key string, f File, title string) (string, error) {
	r := []rune(strings.TrimSpace(title))
	code, body, err := postForm(ctx, imgbbURL+"?key="+url.QueryEscape(strings.TrimSpace(key)), "",
		[][2]string{{"name", string(r[:min(len(r), 80)])}}, "image", []File{f})
	if err != nil {
		return "", err
	}
	return parseImgBB(code, body)
}

func parseImgBB(code int, body []byte) (string, error) {
	var r struct {
		Data  struct{ URL string }
		Error struct{ Message string }
	}
	if json.Unmarshal(body, &r) != nil {
		return "", fmt.Errorf("ImgBB %d: %s", code, short(body))
	}
	if code/100 == 2 && r.Data.URL != "" {
		return r.Data.URL, nil
	}
	if r.Error.Message != "" {
		return "", errors.New("ImgBB: " + r.Error.Message)
	}
	return "", fmt.Errorf("ImgBB returned %d", code)
}

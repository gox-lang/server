package serverruntime

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gox-lang/gox"
)

func TestFormPreservesOriginalBody(t *testing.T) {
	raw := "guide=A%20B&tag=first&tag=second&space=+&escape=%2f&empty="
	req := httptest.NewRequest("POST", "/?query=only", strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	built := buildRequest(req)
	defer req.Body.Close()
	if v, _ := built.Form.Fields.Get("guide"); v != "A B" {
		t.Fatal(v)
	}
	if v, _ := built.Form.Fields.GetAll("tag"); len(v) != 2 {
		t.Fatal(v)
	}
	if built.Form.Fields.Has("query") {
		t.Fatal("query leaked into form")
	}
	got, err := built.Body.GetBytes()
	if err != nil || string(got) != raw {
		t.Fatalf("raw body = %q, error = %v", got, err)
	}
	text, err := built.Body.ToText()
	if err != nil || text != raw {
		t.Fatal("repeat read failed", err)
	}
	var out bytes.Buffer
	if _, err = built.Body.WriteTo(&out); err != nil || out.String() != raw {
		t.Fatal("cached WriteTo failed", err)
	}
}

func TestMultipartPreservesOriginalBodyAndFiles(t *testing.T) {
	var wire bytes.Buffer
	writer := multipart.NewWriter(&wire)
	_ = writer.WriteField("name", "España")
	part, err := writer.CreateFormFile("file", "file.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, strings.Repeat("x", 2<<20))
	_ = writer.Close()
	// MIME epilogue must be retained too, even when the parser stops early.
	wire.WriteString("\r\noriginal epilogue")
	raw := append([]byte(nil), wire.Bytes()...)
	req := httptest.NewRequest("POST", "/", bytes.NewReader(raw))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	built := buildRequest(req)
	defer req.Body.Close()
	if req.MultipartForm != nil {
		defer req.MultipartForm.RemoveAll()
	}
	if name, _ := built.Form.Fields.Get("name"); name != "España" {
		t.Fatal(name)
	}
	file, ok := built.Form.Files.Get("file")
	if !ok || file.Size() != 2<<20 {
		t.Fatal("file missing")
	}
	got, err := built.Body.GetBytes()
	if err != nil || !bytes.Equal(raw, got) {
		t.Fatalf("body lengths: want %d got %d; %v", len(raw), len(got), err)
	}
	reader, err := file.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	contents, err := io.ReadAll(reader)
	if err != nil || len(contents) != 2<<20 {
		t.Fatal("file unavailable after raw body", err)
	}
}

func TestFormBodyResetBetweenRequests(t *testing.T) {
	body := gox.NewBody(nil, "")
	for _, raw := range []string{"a=first", "a=second"} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		built := buildRequestWithBody(req, body)
		got, err := built.Body.ToText()
		_ = req.Body.Close()
		if err != nil || got != raw {
			t.Fatalf("body=%q err=%v", got, err)
		}
	}
}

func TestFormPreservationLimitsAndErrors(t *testing.T) {
	t.Run("default limit", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/", strings.NewReader("a="+strings.Repeat("x", 10<<20)))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		built := buildRequest(req)
		defer req.Body.Close()
		if !built.Form.Fields.IsEmpty() {
			t.Fatal("standard form limit bypassed")
		}
	})
	t.Run("explicit larger limit", func(t *testing.T) {
		raw := "a=" + strings.Repeat("x", (10<<20)+1)
		req := httptest.NewRequest("POST", "/", nil)
		req.Body = http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader(raw)), int64(len(raw)))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		built := buildRequest(req)
		defer req.Body.Close()
		if value, _ := built.Form.Fields.Get("a"); len(value) != len(raw)-2 {
			t.Fatal("explicit limit changed")
		}
		got, err := built.Body.ToText()
		if err != nil || got != raw {
			t.Fatal("body lost", err)
		}
	})
	t.Run("explicit smaller limit", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/", nil)
		req.Body = http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader("a=123456")), 4)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		built := buildRequest(req)
		defer req.Body.Close()
		if !built.Form.Fields.IsEmpty() {
			t.Fatal("caller limit bypassed")
		}
		_, err := built.Body.GetBytes()
		var limit *http.MaxBytesError
		if !errors.As(err, &limit) {
			t.Fatalf("lost body error: %v", err)
		}
	})
	t.Run("read failure", func(t *testing.T) {
		failure := errors.New("read failure")
		req := httptest.NewRequest("POST", "/", nil)
		req.Body = io.NopCloser(io.MultiReader(strings.NewReader("a=partial"), bodyReadError{failure}))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		built := buildRequest(req)
		defer req.Body.Close()
		if _, err := built.Body.GetBytes(); !errors.Is(err, failure) {
			t.Fatal("read failure lost", err)
		}
	})
	t.Run("malformed form keeps raw bytes", func(t *testing.T) {
		raw := "a=%GG&b=valid"
		req := httptest.NewRequest("POST", "/", strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		built := buildRequest(req)
		defer req.Body.Close()
		if !built.Form.Fields.IsEmpty() {
			t.Fatal("changed form error behavior")
		}
		got, err := built.Body.ToText()
		if err != nil || got != raw {
			t.Fatal("malformed body lost", err)
		}
	})
}

func TestFormPreservationSpillCleanup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	for _, readBody := range []bool{false, true} {
		req := httptest.NewRequest("POST", "/", strings.NewReader("a="+strings.Repeat("x", formBodyMemory+1)))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		built := buildRequest(req)
		files, _ := filepath.Glob(filepath.Join(dir, "gox-request-body-*"))
		if len(files) != 1 {
			t.Fatalf("expected spill file, got %v", files)
		}
		info, err := os.Stat(files[0])
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("unsafe temporary file", err)
		}
		if readBody {
			if _, err = built.Body.WriteTo(io.Discard); err != nil {
				t.Fatal(err)
			}
		}
		closePreservedFormBody(req)
		closePreservedFormBody(req)
		files, _ = filepath.Glob(filepath.Join(dir, "gox-request-body-*"))
		if len(files) != 0 {
			t.Fatal("temporary file leaked")
		}
	}
}

func TestFormPreservationDiskFailure(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing-directory"))
	req := httptest.NewRequest("POST", "/", strings.NewReader("a="+strings.Repeat("x", formBodyMemory+1)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	built := buildRequest(req)
	defer req.Body.Close()
	if _, err := built.Body.GetBytes(); err == nil {
		t.Fatal("recording failure hidden")
	}
}

func TestRuntimeFormBodyAliasesAndCleanup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	raw := "a=" + strings.Repeat("x", formBodyMemory+1)
	calls := 0
	handler := func(ctx *gox.Context) {
		calls++
		if calls == 1 {
			return
		} // cleanup even when the handler never reads the raw body
		got, err := ctx.Request.Body.ToText()
		if err != nil || got != raw {
			t.Error("Request.Body", err)
		}
		alias, err := ctx.Body.ToText()
		if err != nil || alias != raw {
			t.Error("ctx.Body", err)
		}
		if ctx.Request.Body != ctx.Body {
			t.Error("body aliases differ")
		}
	}
	runtime := newHotBenchmarkRuntime(handler)
	defer runtime.Close()
	runtime.state().Methods = NewMethodPolicy([]string{"GET", "POST"})
	runtime.goxRoutes["/index"].HTTPHandlers["POST"] = handler
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest("POST", "/", strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		runtime.ServeHTTP(httptest.NewRecorder(), req)
		files, _ := filepath.Glob(filepath.Join(dir, "gox-request-body-*"))
		if len(files) != 0 {
			t.Fatal("runtime leaked spill file")
		}
	}
	if calls != 2 {
		t.Fatal("handler did not run")
	}
}

func BenchmarkBuildRequestFormBody(b *testing.B) {
	for _, kind := range []string{"urlencoded", "text"} {
		b.Run(kind, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				req := httptest.NewRequest("POST", "/", strings.NewReader("guide=ORDER-1&amount=12.53"))
				contentType := "text/plain"
				if kind == "urlencoded" {
					contentType = "application/x-www-form-urlencoded"
				}
				req.Header.Set("Content-Type", contentType)
				_ = buildRequest(req)
				closePreservedFormBody(req)
			}
		})
	}
}

func TestRuntimeSignedFormPostback(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw := "guide=ORDER%201&amount=12.53&tag=a&tag=b"
	hash := sha256.Sum256([]byte(raw))
	signature, err := ecdsa.SignASN1(rand.Reader, key, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	handler := func(ctx *gox.Context) {
		body, readErr := ctx.Request.Body.GetBytes()
		header, _ := ctx.Request.Headers.Get("Noti-Milo-Signature")
		decoded, decodeErr := base64.StdEncoding.DecodeString(header)
		digest := sha256.Sum256(body)
		ctx.Response.Headers.Set("Content-Type", "text/plain")
		if readErr != nil || decodeErr != nil || !ecdsa.VerifyASN1(&key.PublicKey, digest[:], decoded) {
			ctx.Response.Status.SetCode(401)
			ctx.Writer.WriteRawString("invalid signature")
			return
		}
		guide, _ := ctx.Request.Form.Fields.Get("guide")
		if guide != "ORDER 1" {
			t.Error("parsed fields unavailable")
		}
		ctx.Writer.WriteRawString("ok")
	}
	runtime := newHotBenchmarkRuntime(handler)
	defer runtime.Close()
	runtime.state().Methods = NewMethodPolicy([]string{"GET", "POST"})
	runtime.goxRoutes["/index"].HTTPHandlers["POST"] = handler
	server := httptest.NewServer(runtime)
	defer server.Close()
	for _, tc := range []struct {
		body   string
		status int
	}{{raw, 200}, {raw + "0", 401}} {
		req, _ := http.NewRequest("POST", server.URL+"/", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Noti-Milo-Signature", base64.StdEncoding.EncodeToString(signature))
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tc.status {
			t.Fatalf("status=%d body=%q err=%v", res.StatusCode, body, err)
		}
		if tc.status == 200 && string(body) != "ok" {
			t.Fatalf("unexpected acknowledgment: %q", body)
		}
	}
}

func TestMultipartDiskFileSurvivesRawBodyRead(t *testing.T) {
	var wire bytes.Buffer
	writer := multipart.NewWriter(&wire)
	file, err := writer.CreateFormFile("file", "large.bin")
	if err != nil {
		t.Fatal(err)
	}
	size := defaultMultipartMemory + 1024
	_, _ = io.CopyN(file, strings.NewReader(strings.Repeat("x", size)), int64(size))
	_ = writer.Close()
	req := httptest.NewRequest("POST", "/", bytes.NewReader(wire.Bytes()))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	built := buildRequest(req)
	defer req.Body.Close()
	if req.MultipartForm == nil {
		t.Fatal("multipart unavailable")
	}
	defer req.MultipartForm.RemoveAll()
	parsed, ok := built.Form.Files.Get("file")
	if !ok {
		t.Fatal("file unavailable")
	}
	first, err := parsed.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := first.(*os.File); !ok {
		t.Fatal("expected file on disk")
	}
	first.Close()
	if _, err = built.Body.WriteTo(io.Discard); err != nil {
		t.Fatal(err)
	}
	second, err := parsed.Open()
	if err != nil {
		t.Fatal("raw-body cleanup removed upload", err)
	}
	defer second.Close()
	count, err := io.Copy(io.Discard, second)
	if err != nil || count != int64(size) {
		t.Fatal("upload changed", count, err)
	}
}

func TestPreservedBodyWriteToStreamingSemantics(t *testing.T) {
	req := httptest.NewRequest("POST", "/", strings.NewReader("a=original"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	built := buildRequest(req)
	defer req.Body.Close()
	var out bytes.Buffer
	n, err := built.Body.WriteTo(&out)
	if err != nil || n != 10 || out.String() != "a=original" {
		t.Fatal("WriteTo changed", n, err)
	}
	// As with the SDK's uncached Body, streaming WriteTo is consuming.
	after, err := built.Body.GetBytes()
	if err != nil || len(after) != 0 {
		t.Fatal("streaming semantics changed", err)
	}
	if value, _ := built.Form.Fields.Get("a"); value != "original" {
		t.Fatal("form fields changed")
	}
}

func TestNonFormBodyRemainsLazy(t *testing.T) {
	for _, kind := range []string{"text/plain", "application/json", "application/octet-stream"} {
		t.Run(kind, func(t *testing.T) {
			source := &trackingRequestReader{Reader: strings.NewReader(`{"test":"body"}`)}
			req := httptest.NewRequest("POST", "/", nil)
			req.Body = source
			req.Header.Set("Content-Type", kind)
			built := buildRequest(req)
			if source.reads != 0 || req.Body != source {
				t.Fatal("non-form body consumed or wrapped eagerly")
			}
			raw, err := built.Body.ToText()
			if err != nil || raw != `{"test":"body"}` {
				t.Fatal(raw, err)
			}
		})
	}
}

type trackingRequestReader struct {
	io.Reader
	reads int
}

func (r *trackingRequestReader) Read(p []byte) (int, error) { r.reads++; return r.Reader.Read(p) }
func (*trackingRequestReader) Close() error                 { return nil }

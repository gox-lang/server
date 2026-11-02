package serverruntime

import (
	"bytes"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"reflect"
	"sync"

	"github.com/gox-lang/gox"
)

// Keep small forms in memory; raw multipart uploads spill to a private file.
// This is a buffering threshold, not a new request-size limit.
const formBodyMemory = 1 << 20

// ParseForm gives MaxBytesReader precedence over its own 10 MiB default.
// Compare the type returned by the public factory without inspecting its fields.
var maxBytesReaderType = reflect.TypeOf(http.MaxBytesReader(nil, http.NoBody, 0))

type formBodyCapture struct {
	source   io.ReadCloser
	memory   bytes.Buffer
	file     *os.File
	size     int64
	err      error
	once     sync.Once
	closeErr error
}

func (c *formBodyCapture) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	n, readErr := c.source.Read(p)
	if n > 0 {
		if err := c.record(p[:n]); err != nil {
			c.err = err
			return n, err
		}
	}
	if readErr != nil && readErr != io.EOF {
		c.err = readErr
	}
	return n, readErr
}

func (c *formBodyCapture) record(p []byte) error {
	if c.file == nil && c.memory.Len()+len(p) > formBodyMemory {
		file, err := os.CreateTemp("", "gox-request-body-*")
		if err != nil {
			return err
		}
		c.file = file
		if _, err = file.Write(c.memory.Bytes()); err != nil {
			return err
		}
		c.memory = bytes.Buffer{}
	}
	var err error
	if c.file != nil {
		_, err = c.file.Write(p)
	} else {
		_, err = c.memory.Write(p)
	}
	if err == nil {
		c.size += int64(len(p))
	}
	return err
}

func (c *formBodyCapture) Close() error {
	c.once.Do(func() {
		c.closeErr = c.source.Close()
		if c.file != nil {
			name := c.file.Name()
			c.closeErr = errors.Join(c.closeErr, c.file.Close(), os.Remove(name))
		}
		c.memory = bytes.Buffer{}
	})
	return c.closeErr
}

type preservedFormBody struct {
	io.Reader
	capture *formBodyCapture
}

func (b *preservedFormBody) Close() error { return b.capture.Close() }

type bodyReadError struct{ err error }

func (r bodyReadError) Read([]byte) (int, error) { return 0, r.err }

// Capture only what the standard parser consumes. Replay that prefix followed
// by the untouched stream, including a multipart epilogue. No form re-encoding.
func preserveFormBody(req *http.Request, body *gox.Body, contentType string) func() {
	if req.Body == nil {
		return func() {}
	}
	capture := &formBodyCapture{source: req.Body}
	req.Body = capture
	if reflect.TypeOf(capture.source) == maxBytesReaderType {
		// The original reader still enforces the caller's exact limit and callback.
		// This outer marker only prevents ParseForm from imposing a second limit.
		req.Body = http.MaxBytesReader(nil, capture, math.MaxInt64)
	}
	return func() {
		var prefix io.Reader = bytes.NewReader(capture.memory.Bytes())
		if capture.file != nil {
			prefix = io.NewSectionReader(capture.file, 0, capture.size)
		}
		var reader io.Reader = io.MultiReader(prefix, capture.source)
		if capture.err != nil {
			// Never present a partial read or failed recording as a valid body.
			reader = bodyReadError{capture.err}
		}
		replay := &preservedFormBody{Reader: reader, capture: capture}
		req.Body = replay
		if !gox.ResetRuntimeBody(*body, replay, contentType) {
			*body = gox.NewBody(replay, contentType)
		}
	}
}

// The handler may never read Body, so request completion also owns cleanup.
func closePreservedFormBody(req *http.Request) {
	if body, ok := req.Body.(*preservedFormBody); ok {
		_ = body.Close()
	}
}

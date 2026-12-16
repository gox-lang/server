package serverruntime

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gox-lang/gox"
)

type shortRestartDrain struct{ *runtimeListeners }

func (s shortRestartDrain) ShutdownForRestart(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	return s.runtimeListeners.ShutdownForRestart(ctx)
}

func TestRestartWithActiveSSEPreservesRestartRequest(t *testing.T) {
	stopped := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(stopped)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: ready\n\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	address := server.Listener.Addr().String()
	group := &runtimeListeners{servers: []*http.Server{server.Config}, listeners: []net.Listener{server.Listener}}
	runtime := newHotBenchmarkRuntime(func(*gox.Context) {})
	request := RestartRequest{Reason: RestartReasonGoSourceChanged, ChangedRelPath: "lib/payment.go"}
	err = runtime.finishRuntimeRestart(shortRestartDrain{group}, request)
	got, ok := RestartRequestFromError(err)
	if !ok || got.ChangedRelPath != request.ChangedRelPath {
		t.Fatalf("restart lost: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("SSE request was not canceled")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("restart port unavailable: %v", err)
	}
	listener.Close()
}

func TestRestartShutdownDoesNotHideCancellation(t *testing.T) {
	// An explicit cancellation is not the bounded graceful-drain timeout.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ready"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	group := &runtimeListeners{servers: []*http.Server{server.Config}}
	if err := group.ShutdownForRestart(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation hidden: %v", err)
	}
}

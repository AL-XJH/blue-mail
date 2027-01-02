package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Use a real blocking connection while shortening the writer's requested
// deadline so a paused reader can be exercised without a long-running test.
type eventStreamResponseWriter struct {
	conn         net.Conn
	header       http.Header
	buffered     bool
	pending      bytes.Buffer
	deadlines    []time.Time
	flushes      int
	failFlushAt  int
	deadlineMu   sync.Mutex
	keepDeadline bool
	writeStarted chan struct{}
	startOnce    sync.Once
}

func (w *eventStreamResponseWriter) Header() http.Header { return w.header }
func (w *eventStreamResponseWriter) WriteHeader(int)     {}

func (w *eventStreamResponseWriter) Write(p []byte) (int, error) {
	if w.buffered {
		return w.pending.Write(p)
	}
	w.signalWriteStarted()
	return w.conn.Write(p)
}

func (w *eventStreamResponseWriter) signalWriteStarted() {
	if w.writeStarted != nil {
		w.startOnce.Do(func() { close(w.writeStarted) })
	}
}

func (w *eventStreamResponseWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadlineMu.Lock()
	w.deadlines = append(w.deadlines, deadline)
	w.deadlineMu.Unlock()
	if !deadline.IsZero() && !w.keepDeadline {
		deadline = time.Now().Add(30 * time.Millisecond)
	}
	return w.conn.SetWriteDeadline(deadline)
}

func (w *eventStreamResponseWriter) Flush() { _ = w.FlushError() }

func (w *eventStreamResponseWriter) FlushError() error {
	w.flushes++
	if w.flushes == w.failFlushAt {
		return errors.New("stream flush failed")
	}
	if !w.buffered {
		return nil
	}
	w.signalWriteStarted()
	_, err := w.conn.Write(w.pending.Bytes())
	w.pending.Reset()
	return err
}

func waitForEventStreamSubscription(t *testing.T, a *App, userID string) {
	t.Helper()
	timeout := time.NewTimer(time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		a.syncEventsMu.Lock()
		subscribed := false
		for _, id := range a.syncEventClients {
			subscribed = subscribed || id == userID
		}
		a.syncEventsMu.Unlock()
		if subscribed {
			return
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatal("stream did not subscribe")
		}
	}
}

func TestEventStreamReleasesResourcesAfterOutputFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		buffered    bool
		update      bool
		failFlushAt int
	}{
		{"initial-write-timeout", false, false, 0},
		{"initial-flush-timeout", true, false, 0},
		{"update-write-timeout", false, true, 0},
		{"update-flush-timeout", true, true, 0},
		{"initial-flush-error", true, false, 1},
		{"update-flush-error", true, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &App{}
			user := &User{ID: "event-reader"}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), userContextKey, user))
			conn, peer := net.Pipe()
			w := &eventStreamResponseWriter{conn: conn, header: make(http.Header), buffered: tc.buffered, failFlushAt: tc.failFlushAt}
			done := make(chan struct{})
			t.Cleanup(func() {
				cancel()
				peer.Close()
				conn.Close()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("stream did not stop during cleanup")
				}
			})
			var initialRead chan error
			if tc.update {
				initialRead = make(chan error, 1)
				go func() {
					reader := bufio.NewReader(peer)
					for {
						line, err := reader.ReadString('\n')
						if err != nil || line == "\n" {
							initialRead <- err
							return
						}
					}
				}()
			}
			started := time.Now()
			go func() {
				defer close(done)
				a.handleEvents(w, httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(ctx))
			}()
			if tc.update {
				select {
				case err := <-initialRead:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Second):
					t.Fatal("initial event was not received")
				}
				waitForEventStreamSubscription(t, a, user.ID)
				a.publishSyncEventToAll()
			}
			select {
			case <-done:
			case <-time.After(300 * time.Millisecond):
				t.Fatal("output failure did not stop the event stream")
			}
			if len(w.deadlines) == 0 || !w.deadlines[0].After(started) || w.deadlines[0].Sub(started) > 30*time.Second {
				t.Fatalf("initial write has no bounded deadline: %v", w.deadlines)
			}
			a.syncEventsMu.Lock()
			slots, subscriptions := a.sseConnections[user.ID], len(a.syncEventClients)
			a.syncEventsMu.Unlock()
			if slots != 0 || subscriptions != 0 {
				t.Fatalf("resources retained: slots=%d subscriptions=%d", slots, subscriptions)
			}
		})
	}
}

type eventStreamDeadlineWriter struct{ http.ResponseWriter }

func (w eventStreamDeadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w eventStreamDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		deadline = time.Now().Add(30 * time.Millisecond)
	}
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
}

func TestEventStreamContinuesAfterIdle(t *testing.T) {
	for _, protocol := range []string{"http1", "http2"} {
		t.Run(protocol, func(t *testing.T) {
			a := &App{}
			user := &User{ID: "event-reader"}
			done := make(chan struct{})
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				ctx := context.WithValue(r.Context(), userContextKey, user)
				a.handleEvents(eventStreamDeadlineWriter{w}, r.WithContext(ctx))
			}))
			server.EnableHTTP2 = protocol == "http2"
			server.StartTLS()
			defer server.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			client := server.Client()
			client.Timeout = 2 * time.Second
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if want := map[string]int{"http1": 1, "http2": 2}[protocol]; resp.ProtoMajor != want {
				t.Fatalf("protocol=%s, want %s", resp.Proto, protocol)
			}
			reader := bufio.NewReader(resp.Body)
			readEvent := func() string {
				t.Helper()
				var event strings.Builder
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						t.Fatal(err)
					}
					event.WriteString(line)
					if line == "\n" {
						return event.String()
					}
				}
			}
			if got := readEvent(); got != "event: sync\ndata: {\"status\":\"connected\"}\n\n" {
				t.Fatalf("unexpected initial event %q", got)
			}
			waitForEventStreamSubscription(t, a, user.ID)
			// Idle longer than the shortened write deadline before the next update.
			<-time.After(60 * time.Millisecond)
			a.publishSyncEventToAll()
			if got := readEvent(); got != "event: sync\ndata: {\"status\":\"updated\"}\n\n" {
				t.Fatalf("unexpected update %q", got)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("request cancellation did not stop the stream")
			}
		})
	}
}

func TestEventStreamAppCloseAllowsHTTPShutdown(t *testing.T) {
	a := &App{}
	user := &User{ID: "event-reader"}
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		ctx := context.WithValue(r.Context(), userContextKey, user)
		a.handleEvents(w, r.WithContext(ctx))
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	waitForEventStreamSubscription(t, a, user.ID)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	shutdownCtx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	if err := server.Config.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("HTTP shutdown with an open event stream: %v", err)
	}
	select {
	case <-done:
	default:
		t.Fatal("HTTP shutdown completed with an active stream")
	}
	a.syncEventsMu.Lock()
	slots, subscriptions := a.sseConnections[user.ID], len(a.syncEventClients)
	a.syncEventsMu.Unlock()
	if slots != 0 || subscriptions != 0 {
		t.Fatalf("shutdown retained slots=%d subscriptions=%d", slots, subscriptions)
	}
}

func TestEventStreamShutdownInterruptsBlockedOutput(t *testing.T) {
	for _, buffered := range []bool{false, true} {
		name := "write"
		if buffered {
			name = "flush"
		}
		t.Run(name, func(t *testing.T) {
			a := &App{}
			conn, peer := net.Pipe()
			w := &eventStreamResponseWriter{conn: conn, header: make(http.Header), buffered: buffered, keepDeadline: true, writeStarted: make(chan struct{})}
			ctx := context.WithValue(t.Context(), userContextKey, &User{ID: "event-reader"})
			done := make(chan struct{})
			t.Cleanup(func() { peer.Close(); conn.Close(); <-done })
			go func() {
				defer close(done)
				a.handleEvents(w, httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(ctx))
			}()
			select {
			case <-w.writeStarted:
			case <-time.After(time.Second):
				t.Fatal("stream did not start writing")
			}
			var stop sync.WaitGroup
			for range 8 {
				stop.Go(a.StopEventStreams)
			}
			stop.Wait()
			select {
			case <-done:
			case <-time.After(200 * time.Millisecond):
				t.Fatal("shutdown did not interrupt blocked output")
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			a.handleEvents(recorder, httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(ctx))
			if recorder.Body.Len() != 0 {
				t.Fatalf("a new stream started during shutdown: %q", recorder.Body.String())
			}
		})
	}
}

func TestEventStreamHTTPShutdownNotification(t *testing.T) {
	a := &App{}
	done := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		ctx := context.WithValue(r.Context(), userContextKey, &User{ID: "event-reader"})
		a.handleEvents(w, r.WithContext(ctx))
	}))
	server.Config.RegisterOnShutdown(a.StopEventStreams)
	server.Start()
	defer server.Close()
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	waitForEventStreamSubscription(t, a, "event-reader")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := server.Config.Shutdown(ctx); err != nil {
		t.Fatalf("HTTP shutdown failed: %v", err)
	}
	select {
	case <-done:
	default:
		t.Fatal("HTTP shutdown returned before the stream ended")
	}
}

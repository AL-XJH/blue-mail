package app

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeConcurrentLogoPNG(tb testing.TB, dir, slug string, tint byte) []byte {
	tb.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(i/4), byte(i/4096), tint, 255
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, slug+".png"), encoded.Bytes(), 0600); err != nil {
		tb.Fatal(err)
	}
	return encoded.Bytes()
}

func concurrentSenderLogoReads(tb testing.TB, a *App, dir, slug string, workers int) []senderLogoCacheEntry {
	tb.Helper()
	entries := make([]senderLogoCacheEntry, workers)
	errors := make([]error, workers)
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(workers)
	for i := range entries {
		done.Go(func() {
			ready.Done()
			<-start
			entries[i], errors[i] = a.readSenderLogo(dir, slug)
		})
	}
	ready.Wait()
	close(start)
	done.Wait()
	for i, err := range errors {
		if err != nil || entries[i].data == nil {
			tb.Fatalf("reader %d: image missing, err=%v", i, err)
		}
	}
	return entries
}

func TestSenderLogoConcurrentColdPNGUsesOneLoad(t *testing.T) {
	dir := t.TempDir()
	want := writeConcurrentLogoPNG(t, dir, "report", 17)
	a := &App{}
	clearSenderLogoCache()
	t.Cleanup(clearSenderLogoCache)
	for round := range 2 {
		if round > 0 {
			// Replacing a file invalidates the cached version, as after a pack update.
			want = writeConcurrentLogoPNG(t, dir, "replacement", 39)
			if err := os.Rename(filepath.Join(dir, "replacement.png"), filepath.Join(dir, "report.png")); err != nil {
				t.Fatal(err)
			}
		}
		entries := concurrentSenderLogoReads(t, a, dir, "report", 16)
		loads := make(map[*byte]struct{})
		for _, entry := range entries {
			if !bytes.Equal(entry.data, want) || entry.contentType != "image/png" || entry.etag == "" || entry.etag != entries[0].etag {
				t.Fatal("concurrent readers received different file bytes or metadata")
			}
			loads[&entry.data[0]] = struct{}{}
		}
		if len(loads) != 1 {
			t.Errorf("round %d: same file was loaded into %d buffers, want one shared load", round, len(loads))
		}
	}
}

func TestSenderLogoColdLoadsForDifferentPathsProceed(t *testing.T) {
	dir := t.TempDir()
	writeConcurrentLogoPNG(t, dir, "first", 17)
	writeConcurrentLogoPNG(t, dir, "second", 39)
	clearSenderLogoCache()
	t.Cleanup(clearSenderLogoCache)
	unlock := lockSenderLogoLoad(filepath.Join(dir, "first.png"))
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	a := &App{}
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := a.readSenderLogo(dir, "first")
		first <- err
	}()
	go func() {
		_, err := a.readSenderLogo(dir, "second")
		second <- err
	}()
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("another image waited for the blocked path")
	}
	select {
	case <-first:
		t.Fatal("blocked path completed before its load lock was released")
	default:
	}
	release()
	select {
	case err := <-first:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked path did not resume")
	}
	senderLogoLoads.mu.Lock()
	active := len(senderLogoLoads.active)
	senderLogoLoads.mu.Unlock()
	if active != 0 {
		t.Errorf("completed reads retained %d load locks", active)
	}
}

func TestSenderLogoColdLoadReleasesWaitersOnReadFailure(t *testing.T) {
	dir := t.TempDir()
	writeConcurrentLogoPNG(t, dir, "report", 17)
	path := filepath.Join(dir, "report.png")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 16)
	for range 16 {
		go func() {
			_, err := loadSenderLogoFile(path, info, ".png")
			done <- err
		}()
	}
	for range 16 {
		select {
		case err := <-done:
			if !os.IsNotExist(err) {
				t.Fatalf("missing file error=%v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("read failure left a waiting loader blocked")
		}
	}
	writeConcurrentLogoPNG(t, dir, "report", 39)
	concurrentSenderLogoReads(t, &App{}, dir, "report", 16)
	t.Cleanup(clearSenderLogoCache)
}

func BenchmarkSenderLogoConcurrentColdPNG(b *testing.B) {
	dir := b.TempDir()
	writeConcurrentLogoPNG(b, dir, "report", 17)
	a := &App{}
	b.Cleanup(clearSenderLogoCache)
	b.ReportAllocs()
	for b.Loop() {
		clearSenderLogoCache()
		concurrentSenderLogoReads(b, a, dir, "report", 8)
	}
}

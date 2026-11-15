package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// 再試行の待ち時間でテストを遅くしない。
func noBackoff(t *testing.T) {
	t.Helper()
	old := retryBackoff
	retryBackoff = 0
	t.Cleanup(func() { retryBackoff = old })
}

func TestGetWithRetrySucceedsAfterTransientFailures(t *testing.T) {
	noBackoff(t)

	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := atomic.AddInt32(&calls, 1); n < 3 {
			// TLS ハンドシェイクの取りこぼしを模す。接続ごと切る。
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("hijacker 非対応")
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	res, err := getWithRetry(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("再試行で成功するはずが失敗した: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Errorf("呼び出し回数 = %d, want 3", got)
	}
	if string(res.body) != `{"ok":true}` {
		t.Errorf("body = %q", res.body)
	}
}

func TestGetWithRetryGivesUpAfterMaxAttempts(t *testing.T) {
	noBackoff(t)

	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	res, err := getWithRetry(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("最後の応答は本文つきで返すはず: %v", err)
	}
	if res.status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", res.status)
	}
	if got := atomic.LoadInt32(&calls); got != maxAttempts {
		t.Errorf("呼び出し回数 = %d, want %d", got, maxAttempts)
	}
}

func TestGetWithRetryDoesNotRetryClientErrors(t *testing.T) {
	noBackoff(t)

	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":true,"reason":"bad"}`))
	}))
	defer srv.Close()

	res, err := getWithRetry(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("400 は本文をそのまま返すはず: %v", err)
	}
	if res.status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", res.status)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("呼び出し回数 = %d, want 1（400 はやり直さない）", got)
	}
}

func TestGetWithRetryStopsOnCancel(t *testing.T) {
	noBackoff(t)

	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		// 応答を返さずに固まる回線を模す（キャンセルで切り上げられる）。
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)

	defer cancel()
	if _, err := getWithRetry(ctx, srv.URL); err == nil {
		t.Fatal("キャンセル時はエラーになるはず")
	}
	if got := atomic.LoadInt32(&calls); got >= maxAttempts {
		t.Errorf("キャンセル後も %d 回試した", got)
	}
}

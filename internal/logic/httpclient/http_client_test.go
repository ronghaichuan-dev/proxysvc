package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestHTTPClientDo(t *testing.T) {
	client := NewHTTPClientWithClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if got := r.Header.Get("X-Test"); got != "value" {
			t.Errorf("expected X-Test header value, got %q", got)
		}
		return &http.Response{
			StatusCode: http.StatusCreated,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})})

	resp, err := client.Do(context.Background(), Request{
		Method: http.MethodPost,
		URL:    "https://example.com",
		Headers: http.Header{
			"X-Test": []string{"value"},
		},
	})
	if err != nil {
		t.Fatalf("Do returned error: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected status %d, got %d", http.StatusCreated, resp.StatusCode)
	}
	if string(resp.Body) != `{"ok":true}` {
		t.Fatalf("unexpected response body: %s", resp.Body)
	}
}

func TestHTTPClientPostForm(t *testing.T) {
	client := NewHTTPClientWithClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
			t.Errorf("unexpected content type: %q", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("ReadAll returned error: %v", err)
		}
		if got := string(body); got != "key=value" {
			t.Errorf("unexpected form value: %q", got)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})})

	_, err := client.PostForm(context.Background(), "https://example.com", url.Values{"key": {"value"}})
	if err != nil {
		t.Fatalf("PostForm returned error: %v", err)
	}
}

// TestNewCheckClientDirect 验证无鉴权配置时创建的是直连客户端。
func TestNewCheckClientDirect(t *testing.T) {
	client, err := NewCheckClient(ClientOptions{RequestTimeout: time.Second})
	if err != nil || client == nil {
		t.Fatalf("direct client failed: client=%v err=%v", client, err)
	}
}

// TestNewCompanyClientDirect 验证公司客户端始终直连，不依赖数据库或代理配置。
func TestNewCompanyClientDirect(t *testing.T) {
	client, err := NewCompanyClient(context.Background(), 7, ClientOptions{RequestTimeout: time.Second})
	if err != nil || client == nil {
		t.Fatalf("company direct client failed: client=%v err=%v", client, err)
	}
}

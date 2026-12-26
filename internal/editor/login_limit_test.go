package editor

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestLoginLimiterThresholdCooldownAndExpiry(t *testing.T) {
	now := time.Date(2026, time.December, 25, 12, 0, 0, 0, time.UTC)
	limiter := newLoginLimiter()
	limiter.now = func() time.Time { return now }
	for attempt := 1; attempt < loginFailureLimit; attempt++ {
		if remaining := limiter.fail("192.0.2.10"); remaining != 0 {
			t.Fatalf("attempt %d started cooldown early: %s", attempt, remaining)
		}
	}
	if remaining := limiter.fail("192.0.2.10"); remaining != loginCooldown {
		t.Fatalf("cooldown = %s, want %s", remaining, loginCooldown)
	}
	now = now.Add(loginCooldown - time.Second)
	if remaining := limiter.remaining("192.0.2.10"); remaining != time.Second {
		t.Fatalf("remaining cooldown = %s, want 1s", remaining)
	}
	now = now.Add(time.Second)
	if remaining := limiter.remaining("192.0.2.10"); remaining != 0 {
		t.Fatalf("cooldown did not expire: %s", remaining)
	}
	if remaining := limiter.fail("192.0.2.10"); remaining != 0 {
		t.Fatalf("new failure after cooldown reused old count: %s", remaining)
	}
}

func TestLoginLimiterSuccessfulAuthenticationClearsSource(t *testing.T) {
	limiter := newLoginLimiter()
	for attempt := 0; attempt < loginFailureLimit-1; attempt++ {
		limiter.fail("192.0.2.11")
	}
	limiter.success("192.0.2.11")
	for attempt := 0; attempt < loginFailureLimit-1; attempt++ {
		if remaining := limiter.fail("192.0.2.11"); remaining != 0 {
			t.Fatalf("source remained blocked after success: %s", remaining)
		}
	}
	if remaining := limiter.fail("192.0.2.11"); remaining != loginCooldown {
		t.Fatalf("fresh failure window did not reach threshold: %s", remaining)
	}
}

func TestLoginLimiterBoundsSourcesAndExpiresOverflow(t *testing.T) {
	now := time.Date(2026, time.December, 25, 12, 0, 0, 0, time.UTC)
	limiter := newLoginLimiter()
	limiter.now = func() time.Time { return now }
	for index := 0; index < maxLoginSources; index++ {
		limiter.fail("source-" + strconv.Itoa(index))
	}
	if len(limiter.failures) != maxLoginSources {
		t.Fatalf("tracked %d sources, want cap %d", len(limiter.failures), maxLoginSources)
	}
	for attempt := 1; attempt < loginFailureLimit; attempt++ {
		if remaining := limiter.fail("overflow-source"); remaining != 0 {
			t.Fatalf("overflow bucket blocked early at attempt %d: %s", attempt, remaining)
		}
	}
	if remaining := limiter.fail("another-overflow-source"); remaining != loginCooldown {
		t.Fatalf("overflow bucket did not enforce aggregate cooldown: %s", remaining)
	}
	if len(limiter.failures) != maxLoginSources {
		t.Fatalf("overflow grew source map to %d entries", len(limiter.failures))
	}
	now = now.Add(loginCooldown)
	if remaining := limiter.remaining("overflow-source"); remaining != 0 {
		t.Fatalf("overflow cooldown did not expire: %s", remaining)
	}
	if remaining := limiter.fail("overflow-source"); remaining != 0 {
		t.Fatalf("expired overflow bucket retained its count: %s", remaining)
	}
	limiter.success("valid-overflow-source")
	for attempt := 1; attempt < loginFailureLimit; attempt++ {
		if remaining := limiter.fail("overflow-source"); remaining != 0 {
			t.Fatalf("valid login did not clear overflow bucket at attempt %d: %s", attempt, remaining)
		}
	}
	if remaining := limiter.fail("overflow-source"); remaining != loginCooldown {
		t.Fatalf("overflow bucket did not enforce a fresh threshold: %s", remaining)
	}
}

func TestLoginLimiterConcurrentFailures(t *testing.T) {
	limiter := newLoginLimiter()
	var group sync.WaitGroup
	for index := 0; index < 64; index++ {
		group.Add(1)
		go func() {
			defer group.Done()
			limiter.fail("192.0.2.12")
		}()
	}
	group.Wait()
	if remaining := limiter.remaining("192.0.2.12"); remaining <= 0 {
		t.Fatalf("concurrent failures did not activate a cooldown: %s", remaining)
	}
}

func TestEditorLoginLimiterBlocksAfterThresholdAndSuccessResets(t *testing.T) {
	server, err := ListenWithCodeAt(filepath.Join(t.TempDir(), "gateway.local.yaml"), "127.0.0.1:0", "synthetic-editor-code")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	for attempt := 1; attempt < loginFailureLimit; attempt++ {
		if got := editorRequestStatus(server, "wrong-code"); got != http.StatusUnauthorized {
			t.Fatalf("failed attempt %d returned %d", attempt, got)
		}
	}
	if got := editorRequestStatus(server, server.Code()); got != http.StatusNotFound {
		t.Fatalf("authenticated unknown endpoint returned %d, want 404", got)
	}
	for attempt := 1; attempt < loginFailureLimit; attempt++ {
		if got := editorRequestStatus(server, "wrong-code"); got != http.StatusUnauthorized {
			t.Fatalf("failed attempt after successful login %d returned %d", attempt, got)
		}
	}
	request := httptest.NewRequest(http.MethodGet, server.Address()+"/api/unknown", nil)
	request.Header.Set("Authorization", "Bearer wrong-code")
	request.Header.Set("Origin", server.Address())
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "30" {
		t.Fatalf("threshold response = %d, Retry-After=%q", response.Code, response.Header().Get("Retry-After"))
	}
}

func editorRequestStatus(server *Server, code string) int {
	request := httptest.NewRequest(http.MethodGet, server.Address()+"/api/unknown", nil)
	request.Header.Set("Authorization", "Bearer "+code)
	request.Header.Set("Origin", server.Address())
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	return response.Code
}

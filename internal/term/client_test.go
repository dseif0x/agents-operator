package term

import (
	"net/http"
	"testing"
	"time"
)

// The default client must be one shared instance with an idle timeout: a new
// Transport per call leaked a keep-alive connection (two goroutines) per
// status poll.
func TestDefaultClientIsShared(t *testing.T) {
	p := &Proxy{}
	a, b := p.client(), p.client()
	if a != b {
		t.Fatal("client() returned a new *http.Client per call")
	}
	tr, ok := a.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T", a.Transport)
	}
	if tr.IdleConnTimeout <= 0 || tr.IdleConnTimeout > 5*time.Minute {
		t.Fatalf("IdleConnTimeout = %v, want a bounded idle timeout", tr.IdleConnTimeout)
	}
	custom := &http.Client{}
	if (&Proxy{Client: custom}).client() != custom {
		t.Fatal("a configured Client must be used")
	}
}

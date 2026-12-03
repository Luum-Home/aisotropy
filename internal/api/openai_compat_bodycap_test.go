package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/Luum-Home/aisotropy/internal/auth"
	"github.com/Luum-Home/aisotropy/internal/llm"
)

// countingBody is an endless, never-terminated JSON body that records how many
// bytes the server pulled from it and whether it was closed.
type countingBody struct {
	prefix []byte
	served int
	closed bool
}

func (b *countingBody) Read(p []byte) (int, error) {
	for i := range p {
		if b.served < len(b.prefix) {
			p[i] = b.prefix[b.served]
		} else {
			p[i] = 'z'
		}
		b.served++
	}
	return len(p), nil
}

func (b *countingBody) Close() error {
	b.closed = true
	return nil
}

// TestOpenAICompat_OversizedBodyReadStopsAtCap pins the pre-buffer bound: a
// body far larger than maxOAIRequestBytes is read only up to max+1 bytes, and
// the client still gets the OpenAI error envelope rather than Huma's own
// problem document.
func TestOpenAICompat_OversizedBodyReadStopsAtCap(t *testing.T) {
	wm := newTestWorkingMemory(t)
	handler := newOAIRouter(t, auth.NewJWTBearer(oaiTestSecret), llm.NewStubClient(), wm)
	token := mintTenantJWT(t, "acme", "alice")

	body := &countingBody{prefix: []byte(`{"messages":[{"role":"user","content":"`)}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/chat/completions", nil)
	// A streamed body of unknown length: only the read cap can bound it.
	req.Body = body
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body = %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Error oaiErrorBody `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("not an OpenAI error envelope: %s (%v)", rec.Body.String(), err)
	}
	if envelope.Error.Type != oaiErrTypeInvalidRequest || !strings.Contains(envelope.Error.Message, "byte limit") {
		t.Fatalf("error = %+v, want invalid_request_error mentioning the byte limit", envelope.Error)
	}
	if body.served > maxOAIRequestBytes+1 {
		t.Fatalf("server read %d bytes, want at most %d", body.served, maxOAIRequestBytes+1)
	}
}

func TestOAICapBody_ForwardsCloseAndCapsRead(t *testing.T) {
	body := &countingBody{}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
	req.Body = body
	ctx := humatest.NewContext(&huma.Operation{}, req, httptest.NewRecorder())

	var got huma.Context
	oaiCapBody(ctx, func(c huma.Context) { got = c })
	if got == nil {
		t.Fatal("next was not called")
	}
	n, err := io.Copy(io.Discard, got.BodyReader())
	if err != nil {
		t.Fatalf("read capped body: %v", err)
	}
	if n != maxOAIRequestBytes+1 {
		t.Fatalf("capped body yielded %d bytes, want %d", n, maxOAIRequestBytes+1)
	}
	closer, ok := got.BodyReader().(io.Closer)
	if !ok {
		t.Fatal("capped body lost the request body's Close")
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if !body.closed {
		t.Fatal("Close did not reach the request body")
	}
}

func TestOAICapBody_NilBodyPassesThrough(t *testing.T) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", nil)
	req.Body = nil
	ctx := humatest.NewContext(&huma.Operation{}, req, httptest.NewRecorder())

	var got huma.Context
	oaiCapBody(ctx, func(c huma.Context) { got = c })
	if got != ctx {
		t.Fatal("a request without a body must reach next unchanged")
	}
}

package console

import (
	"net/http"
	"testing"
)

func TestWebhookReplayEndpointsRequireConsoleSession(t *testing.T) {
	h, engine, token := newHandlerFixture(t)
	const bucket = "webhook-console"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	const base = "/api/buckets/" + bucket + "/webhooks"
	if res := do(t, h, http.MethodGet, base+"/failed", "", nil); res.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list: %d %s", res.Code, res.Body)
	}
	const body = `{"id":"7ca7594c-59f5-407f-b781-df3161de9c13"}`
	if res := do(t, h, http.MethodPost, base+"/replay", "", []byte(body)); res.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated replay: %d %s", res.Code, res.Body)
	}
	if res := do(t, h, http.MethodGet, base+"/failed", token, nil); res.Code != http.StatusOK ||
		res.Body.String() != "{\"items\":[]}\n" {
		t.Fatalf("empty failed queue: %d %s", res.Code, res.Body)
	}
	if res := do(t, h, http.MethodPost, base+"/replay", token, []byte(body)); res.Code != http.StatusBadRequest {
		t.Fatalf("replay with durable mode disabled: %d %s", res.Code, res.Body)
	}
}

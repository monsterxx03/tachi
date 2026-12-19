package llm

import (
	"net/http"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTachiTransport_SessionIDHeaders(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		session  string
		wantCC   string
		wantOnly string
	}{
		{"commandcode host gets both", "https://api.commandcode.ai/provider/v1/chat/completions", "sess-1", "sess-1", "sess-1"},
		{"other host gets only tachi header", "https://api.example.com/v1/chat/completions", "sess-1", "", "sess-1"},
		{"no session sends neither", "https://api.commandcode.ai/provider/v1/chat/completions", "", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got http.Header
			tr := &tachiTransport{base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				got = r.Header.Clone()
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})}
			req, err := http.NewRequest(http.MethodPost, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx := req.Context()
			if tc.session != "" {
				ctx = WithSessionID(ctx, tc.session)
			}
			if _, err := tr.RoundTrip(req.WithContext(ctx)); err != nil {
				t.Fatal(err)
			}
			if v := got.Get(commandCodeSessionIDHeader); v != tc.wantCC {
				t.Errorf("%s = %q, want %q", commandCodeSessionIDHeader, v, tc.wantCC)
			}
			if v := got.Get("x-tachi-session-id"); v != tc.wantOnly {
				t.Errorf("x-tachi-session-id = %q, want %q", v, tc.wantOnly)
			}
		})
	}
}

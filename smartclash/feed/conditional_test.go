package feed

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// These tests use only synthetic public hostnames and in-memory transports;
// they never resolve a name or contact an upstream subscription provider.

func conditionalReply(code int, header http.Header, body string) *http.Response {
	return &http.Response{
		StatusCode: code,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    nil,
	}
}

func TestConditionalFetchValidatorsAnd304(t *testing.T) {
	const raw = "https://feed.example.org/sub?token=hidden"
	key := URLKey(raw)
	var calls int
	var seen []string
	transport := roundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		seen = append(seen, req.Header.Get("If-None-Match")+"|"+req.Header.Get("If-Modified-Since"))
		if calls == 1 {
			return conditionalReply(200, http.Header{
				"Etag":                  {`"v1"`},
				"Last-Modified":         {"Mon, 28 Dec 2026 01:00:00 GMT"},
				"Subscription-Userinfo": {"upload=10; download=20; total=100"},
			}, sample), nil
		}
		resp := conditionalReply(304, http.Header{"Retry-After": {"120"}}, "not-a-subscription")
		resp.Request = req
		return resp, nil
	})

	first, err := fetchConditional(t.Context(), raw, "source", Conditional{}, transport, time.Unix(100, 0))
	if err != nil || first.NotModified || len(first.Nodes) != 2 || first.ETag != `"v1"` || first.Modified == "" || first.NextCheck != automaticRefreshSeconds {
		t.Fatalf("first response: %+v, %v", first, err)
	}
	second, err := fetchConditional(t.Context(), raw, "source", Conditional{URLHash: key, ETag: first.ETag, Modified: first.Modified}, transport, time.Unix(100, 0))
	if err != nil || !second.NotModified || second.NextCheck != automaticRefreshSeconds || len(second.Nodes) != 0 {
		t.Fatalf("304 response: %+v, %v", second, err)
	}
	if len(seen) != 2 || seen[1] != `"v1"`+"|"+first.Modified {
		t.Fatalf("conditional headers missing: %+v", seen)
	}
}

func TestConditionalFetchURLChangeDropsValidators(t *testing.T) {
	const oldURL = "https://old.example.org/sub"
	const newURL = "https://new.example.org/sub"
	var got *http.Request
	transport := roundTrip(func(req *http.Request) (*http.Response, error) {
		got = req
		return conditionalReply(200, http.Header{}, sample), nil
	})
	prior := Conditional{URLHash: URLKey(oldURL), ETag: `"old"`, Modified: "Mon, 28 Dec 2026 01:00:00 GMT"}
	if _, err := fetchConditional(t.Context(), newURL, "source", prior, transport, time.Unix(100, 0)); err != nil {
		t.Fatal(err)
	}
	if got.Header.Get("If-None-Match") != "" || got.Header.Get("If-Modified-Since") != "" {
		t.Fatalf("validators crossed URL boundary: %v", got.Header)
	}
}

func TestConditionalFetchRejectsUnsupported304(t *testing.T) {
	const raw = "https://feed.example.org/sub"
	for _, prior := range []Conditional{
		{},
		{URLHash: URLKey(raw)},
		{URLHash: URLKey("https://other.example.org/sub"), ETag: `"v1"`},
	} {
		transport := roundTrip(func(req *http.Request) (*http.Response, error) {
			resp := conditionalReply(304, http.Header{}, "")
			resp.Request = req
			return resp, nil
		})
		if _, err := fetchConditional(t.Context(), raw, "source", prior, transport, time.Unix(100, 0)); !errors.Is(err, errFetch) {
			t.Fatalf("accepted unsupported 304 with %+v: %v", prior, err)
		}
	}
}

func TestConditionalFetchRedirectStripsValidators(t *testing.T) {
	const raw = "https://feed.example.org/sub"
	var hop int
	transport := roundTrip(func(req *http.Request) (*http.Response, error) {
		hop++
		switch hop {
		case 1:
			if req.Header.Get("If-None-Match") != `"v1"` || req.Header.Get("If-Modified-Since") == "" {
				t.Fatalf("origin missed validators: %v", req.Header)
			}
			return conditionalReply(302, http.Header{"Location": {"https://cdn.example.org/sub"}}, ""), nil
		case 2:
			if req.Header.Get("If-None-Match") != "" || req.Header.Get("If-Modified-Since") != "" {
				t.Fatalf("redirect leaked validators: %v", req.Header)
			}
			return conditionalReply(200, http.Header{
				"Etag":          {`"cdn-v1"`},
				"Last-Modified": {"Tue, 29 Dec 2026 01:00:00 GMT"},
			}, sample), nil
		default:
			return nil, errors.New("unexpected hop")
		}
	})
	prior := Conditional{URLHash: URLKey(raw), ETag: `"v1"`, Modified: "Mon, 28 Dec 2026 01:00:00 GMT"}
	result, err := fetchConditional(t.Context(), raw, "source", prior, transport, time.Unix(100, 0))
	if err != nil || result.NotModified || len(result.Nodes) != 2 || hop != 2 || result.ETag != "" || result.Modified != "" {
		t.Fatalf("redirect result: %+v, err=%v, hops=%d", result, err, hop)
	}
}

func TestConditionalFetchRejectsRedirect304(t *testing.T) {
	const raw = "https://feed.example.org/sub"
	var hop int
	transport := roundTrip(func(req *http.Request) (*http.Response, error) {
		hop++
		if hop == 1 {
			return conditionalReply(302, http.Header{"Location": {"https://cdn.example.org/sub"}}, ""), nil
		}
		resp := conditionalReply(304, http.Header{}, "")
		resp.Request = req
		return resp, nil
	})
	prior := Conditional{URLHash: URLKey(raw), ETag: `"v1"`}
	if _, err := fetchConditional(t.Context(), raw, "source", prior, transport, time.Unix(100, 0)); !errors.Is(err, errFetch) {
		t.Fatalf("accepted redirect 304: %v", err)
	}
}

func TestConditionalFetchRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  int64
	}{
		{"120", 120},
		{"0", 0},
		{"-10", 0},
		{"999999", 86400},
		{now.Add(90 * time.Second).Format(http.TimeFormat), 90},
		{now.Add(-90 * time.Second).Format(http.TimeFormat), 0},
		{"not-a-delay", 0},
	} {
		if got := delaySeconds(tc.value, now); got != tc.want {
			t.Errorf("delaySeconds(%q) = %d, want %d", tc.value, got, tc.want)
		}
	}
}

func TestConditionalFetchRetryAfterExtendsCadence(t *testing.T) {
	const raw = "https://feed.example.org/sub"
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	transport := roundTrip(func(req *http.Request) (*http.Response, error) {
		resp := conditionalReply(304, http.Header{"Retry-After": {now.Add(8 * time.Hour).Format(http.TimeFormat)}}, "")
		resp.Request = req
		return resp, nil
	})
	prior := Conditional{URLHash: URLKey(raw), ETag: `"v1"`}
	result, err := fetchConditional(t.Context(), raw, "source", prior, transport, now)
	if err != nil || result.NextCheck != 8*60*60 {
		t.Fatalf("retry-after should extend the cadence: %+v, %v", result, err)
	}
}

func TestConditionalFetchHeaderValidation(t *testing.T) {
	for _, value := range []string{"", "*", "v1", `"a", "b"`, " leading", "trailing ", "bad\rvalue", "bad\nvalue", "bad\x00value", strings.Repeat("a", 257)} {
		if validETag(value) {
			t.Errorf("accepted invalid ETag %q", value)
		}
	}
	if !validETag(`W/"abc"`) {
		t.Fatal("rejected weak ETag")
	}
}

func TestConditionalFetchNilBody304(t *testing.T) {
	const raw = "https://feed.example.org/sub"
	transport := roundTrip(func(req *http.Request) (*http.Response, error) {
		resp := conditionalReply(304, http.Header{"Etag": {`"v2"`}}, "")
		resp.Body = nil
		resp.Request = req
		return resp, nil
	})
	prior := Conditional{URLHash: URLKey(raw), ETag: `"v1"`}
	result, err := fetchConditional(t.Context(), raw, "source", prior, transport, time.Unix(100, 0))
	if err != nil || !result.NotModified || result.ETag != `"v2"` || result.NextCheck != automaticRefreshSeconds {
		t.Fatalf("nil body 304: %+v, %v", result, err)
	}
}

func TestConditionalFetchContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	transport := roundTrip(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	if _, err := fetchConditional(ctx, "https://feed.example.org/sub", "source", Conditional{}, transport, time.Unix(100, 0)); !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected cancel error: %v", err)
	}
}

package smartclash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"smartclash.app/smartclash/feed"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

type importPreview struct {
	Ticket  string
	Sources []struct {
		Name  string
		Names []string
		Count int
	}
	Failures []importFailure
}

func testImportPreview(t *testing.T, s *Service, data string, fetch fetchSource) importPreview {
	t.Helper()
	result, err := s.stageWith(t.Context(), s.live.Load(), command{Data: data}, fetch)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(result)
	if err != nil || apiLeaks(b) || strings.Contains(string(b), "://") {
		t.Fatal("preview exposed private metadata")
	}
	var preview importPreview
	if err = json.Unmarshal(b, &preview); err != nil {
		t.Fatal(err)
	}
	return preview
}

func TestImportPartialBatch(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiImport(t, s, apiRead(t, s), "原有订阅")
	old := "https://old.example.org/feed?token=no-browser-token"
	s.live.Load().c.Sources[0].URL = old
	good := "https://a.example.org/secret?token=no-browser-token"
	bad := "https://bad.example.org/secret?token=no-browser-token"
	other := "https://b.example.org/feed"
	var calls atomic.Int32
	fetch := func(ctx context.Context, raw, id string) ([]feed.Node, feed.Quota, error) {
		calls.Add(1)
		if raw == bad {
			return nil, feed.Quota{}, errors.New("服务商拒绝访问（HTTP 403），请核对订阅地址和套餐状态")
		}
		if raw != good && raw != other {
			t.Error("invalid or duplicate row reached fetch")
		}
		nodes, err := feed.Parse([]byte(apiFixture), id)
		return nodes, feed.Quota{Total: 1024}, err
	}
	data := strings.Join([]string{"", "oops", bad, "", good, old, "https://127.0.0.1/a", good, other, ""}, "\r\n")
	p := testImportPreview(t, s, data, fetch)
	if calls.Load() != 3 || len(p.Sources) != 2 || p.Sources[0].Name != "a.example.org" || p.Sources[1].Name != "b.example.org" || p.Ticket == "" {
		t.Fatal("wrong accepted lines or order")
	}
	if !slices.Equal(p.Sources[0].Names, []string{"东京 01", "Phoenix 02", "香港 03"}) {
		t.Fatal("preview did not contain sanitized node names")
	}
	if len(p.Failures) != 5 || !strings.Contains(p.Failures[1].Reason, "403") {
		t.Fatal("missing provider diagnostic")
	}
	for i, n := range []int{2, 3, 6, 7, 8} {
		if p.Failures[i].Line != n || p.Failures[i].Reason == "" {
			t.Fatalf("wrong original input line %d", n)
		}
	}
	if len(s.pending.changes) != 2 || len(s.live.Load().c.Sources) != 1 {
		t.Fatal("preview mutated live subscriptions")
	}
	saved := apiEdit(t, s, st, command{Op: "apply", Ticket: p.Ticket})
	sources := s.live.Load().c.Sources
	if len(saved.Sources) != 3 || sources[0].URL != old || sources[1].URL != good || sources[2].URL != other || sources[1].Quota.Total != 1024 {
		t.Fatal("apply lost the previous source or saved a failed line")
	}
	if len(saved.Members[saved.Groups[0].ID]) != 9 {
		t.Fatal("accepted sources did not update the group")
	}
}

func TestImportAllFailedRevokesTicket(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiRead(t, s)
	ticket := apiStage(t, s, st, "旧预览")
	post := func(data string, want int) map[string]json.RawMessage {
		var out map[string]json.RawMessage
		cmd := command{Op: "preview", Revision: st.Revision, Data: data}
		if want == 200 {
			apiRequest(t, s, "POST", "", cmd, want, &out)
		} else {
			apiRequest(t, s, "POST", "", cmd, want, nil)
		}
		return out
	}
	invalid := "https://127.0.0.1/a?token=no-browser-token"
	out := post("\n"+invalid+"\n\nhttps://localhost/test", 200)
	if out["ticket"] != nil || string(out["sources"]) != "[]" || s.pending != nil {
		t.Fatal("all-failed preview was applicable")
	}
	var fails []importFailure
	if json.Unmarshal(out["failures"], &fails) != nil || len(fails) != 2 || fails[0].Line != 2 || fails[1].Line != 4 {
		t.Fatal("invalid rows not reported")
	}
	for _, key := range []string{ticket, ""} {
		apiRequest(t, s, "POST", "", command{Op: "apply", Ticket: key, Revision: st.Revision}, 400, nil)
	}
	post(invalid, 400)
	post(strings.Repeat(invalid+"\n", 9), 400)
	if apiRead(t, s).Revision != st.Revision {
		t.Fatal("failed import changed settings")
	}
}

func TestImportFailedFetchIsolation(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiImport(t, s, apiRead(t, s), "已有")
	src := &s.live.Load().c.Sources[0]
	src.URL = "https://feed.example.org/sub?token=no-browser-token"
	refusal := errors.New("订阅令牌无效或已过期（HTTP 403）")
	fail := func(context.Context, string, string) ([]feed.Node, feed.Quota, error) {
		return nil, feed.Quota{}, refusal
	}
	for _, a := range []command{{ID: src.ID}, {Data: "https://other.example.org/test"}} {
		_, err := s.stageWith(t.Context(), s.live.Load(), a, fail)
		if !errors.Is(err, refusal) || s.pending != nil {
			t.Fatal("single-source error changed")
		}
	}
	if apiRead(t, s).Revision != st.Revision || len(src.Nodes) != 3 {
		t.Fatal("failed refresh dropped the previous source")
	}
	leaked := func(_ context.Context, raw, _ string) ([]feed.Node, feed.Quota, error) {
		return nil, feed.Quota{}, fmt.Errorf("error fetching %s", raw)
	}
	p := testImportPreview(t, s, "https://other.example.org/feed?token=no-browser-token\n"+src.URL, leaked)
	if p.Ticket != "" || len(p.Sources) != 0 || len(p.Failures) != 2 {
		t.Fatal("all fetches failed")
	}
}

func TestImportLimitsAndSanitizedNames(t *testing.T) {
	s := apiOpen(t, apiTempDir(t))
	st := apiImport(t, s, apiRead(t, s), "原有")
	fetch := func(_ context.Context, raw, id string) ([]feed.Node, feed.Quota, error) {
		nodes, err := feed.Parse([]byte(strings.Replace(apiFixture, "东京 01", "https://private-fixture.invalid/key?token=no-browser-token", 1)), id)
		if strings.Contains(raw, "large.") {
			many := make([]feed.Node, feed.MaxNodes)
			for i := range many {
				many[i] = nodes[0]
				many[i].ID = fmt.Sprint(i)
			}
			nodes = many
		}
		return nodes, feed.Quota{}, err
	}
	p := testImportPreview(t, s, "https://large.example.org/feed\nhttps://ok.example.org/feed", fetch)
	if len(p.Failures) != 1 || p.Failures[0].Line != 1 || !strings.Contains(p.Failures[0].Reason, "4096") || len(p.Sources) != 1 {
		t.Fatal("cumulative node limit bypassed or smaller source blocked")
	}
	if len(p.Sources[0].Names) != 3 || !strings.HasPrefix(p.Sources[0].Names[0], "节点 ") {
		t.Fatal("preview did not use sanitized names")
	}
	if saved := apiEdit(t, s, st, command{Op: "apply", Ticket: p.Ticket}); len(saved.Sources) != 2 {
		t.Fatal("unexpected sources")
	}
}

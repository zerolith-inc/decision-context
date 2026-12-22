package decisioncontext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sample() AdapterInput {
	return AdapterInput{Questions: Questions{"q": Noul("valid?")}, State: "ok"}
}
func mock(t *testing.T, h http.HandlerFunc) string {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}
func TestAdapters(t *testing.T) {
	for name, newAdapter := range map[string]func(AdapterConfig) Adapter{"typesafe": TypeSafeAdapter, "cloudflare": CloudflareAdapter, "openrouter": OpenRouterAdapter, "orcarouter": OrcaRouterAdapter, "vercel": VercelAdapter, "openai": OpenAICompatAdapter} {
		t.Run(name, func(t *testing.T) {
			var count atomic.Int32
			url := mock(t, func(w http.ResponseWriter, r *http.Request) {
				path := "/v1/systemone"
				if name == "cloudflare" {
					path = "/accounts/id/ai/run/@cf/typesafe/jev"
				}
				if name == "openai" {
					path = "/chat/completions"
				}
				if r.URL.Path != path || r.Header.Get("Authorization") != "Bearer key" || r.Method != "POST" {
					t.Error(r.URL.Path)
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if count.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(429)
					return
				}
				data := `{"answers":{"q":{"noul":1.2}}}`
				if name == "cloudflare" {
					data = `{"success":true,"result":` + data + "}"
				}
				if name == "openai" {
					if payload["response_format"].(map[string]any)["type"] != "json_schema" {
						t.Error(payload)
					}
					data = `{"calibrated":true,"choices":[{"message":{"refusal":"no"}}]}`
				}
				fmt.Fprint(w, data)
			})
			out, err := newAdapter(AdapterConfig{APIKey: "key", AccountID: "id", BaseURL: url + "/"}).Decide(t.Context(), sample())
			if err != nil || count.Load() != 2 || out.Calibrated != (name != "openai") {
				t.Fatal(err, out)
			}
			if name == "openai" {
				check(t, out.Answers["q"].Type, "refusal")
			} else {
				check(t, out.Answers["q"].Noul, 1)
			}
		})
	}
}
func TestNormalize(t *testing.T) {
	url := mock(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"answers":{"a":{"refusal":true},"b":{"choice":"x","scores":{"x":0.7,"y":0.3}},"c":{"score":0.8,"probabilities":{"low":0.2,"high":0.8}}}}`)
	})
	a := TypeSafeAdapter(AdapterConfig{BaseURL: url + "/v1/systemone", APIKey: "key"})
	out, err := a.Decide(t.Context(), AdapterInput{Questions: Questions{"a": Noul("x"), "b": Choice(map[string]string{"x": "", "y": ""}), "c": Score([]string{"low", "high"})}})
	if err != nil {
		t.Fatal(err)
	}
	check(t, out.Answers["a"].Type, "refusal")
	check(t, out.Answers["b"].Confidence, .7)
	check(t, out.Answers["c"].Probabilities, map[string]float64{"0": .2, "1": .8})
}
func TestCancellation(t *testing.T) {
	signal := make(chan struct{}, 1)
	url := mock(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow/v1/systemone" {
			time.Sleep(50 * time.Millisecond)
			return
		}
		signal <- struct{}{}
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
	})
	zero := 0
	_, err := TypeSafeAdapter(AdapterConfig{BaseURL: url + "/slow", APIKey: "k", Timeout: 10 * time.Millisecond, MaxRetries: &zero}).Decide(t.Context(), sample())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-signal:
			time.Sleep(10 * time.Millisecond)
			cancel()
		case <-ctx.Done():
		}
	}()
	_, err = TypeSafeAdapter(AdapterConfig{BaseURL: url, APIKey: "k"}).Decide(ctx, sample())
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestProviders(t *testing.T) {
	url := mock(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<p>Hello &amp; hi</p><script>x</script><!--hide--><div>ok</div>")
			return
		}
		if r.Header.Get("User-Agent") != "decision-context/0.1" || r.Header.Get("Authorization") != "Bearer abc" {
			t.Error(r.Header)
		}
		if r.URL.Path == "/repos/a/b/readme" {
			fmt.Fprint(w, `{"content":"aGk=","encoding":"base64"}`)
			return
		}
		fmt.Fprint(w, `{"title":"test"}`)
	})
	for suffix, id := range map[string]string{"": "repo", "/issues/2": "issue-2", "/pull/1": "pr-1", "/blob/main/README.md": "readme"} {
		cs, err := GitHubProvider(GitHubConfig{URL: "https://github.com/a/b" + suffix, APIBaseURL: url, Token: "abc"}).Fetch(t.Context(), nil)
		if err != nil || cs[0].ID != "github:a/b#"+id || id == "readme" && cs[0].Content != "hi" {
			t.Fatal(cs, err)
		}
	}
	cs, err := HTTPProvider(HTTPConfig{URL: url}).Fetch(t.Context(), nil)
	if err != nil || cs[0].Content != "Hello & hi\nok" {
		t.Fatal(err, cs)
	}
	dir := t.TempDir()
	if err = os.Mkdir(dir+"/sub", 0700); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"x.md": "abc🚀", "sub/b.md": "ok", "a.md": "b\x00"} {
		if err = os.WriteFile(dir+"/"+k, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Symlink(t.TempDir(), dir+"/link"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../x", "link/x"} {
		if _, err = FilesProvider(FilesConfig{BaseDir: dir, Paths: []string{p}}).Fetch(t.Context(), nil); err == nil {
			t.Fatal(p)
		}
	}
	cs, err = FilesProvider(FilesConfig{BaseDir: dir, Paths: []string{"x.md", "**/*.md"}, MaxBytesPerFile: 4}).Fetch(t.Context(), nil)
	if err != nil || len(cs) != 2 || cs[0].ID != "file:sub/b.md" || cs[1].Content != "abc" {
		t.Fatal(cs, err)
	}
}
func TestEngine(t *testing.T) {
	ready := make(chan struct{})
	var trace DecisionTrace
	e := Engine{TraceSink: func(d DecisionTrace) { trace = d }, Providers: []Provider{
		NewProvider(ProviderConfig{Name: "first", Required: true}, func(ctx context.Context, input any) ([]ContextChunk, error) {
			select {
			case <-ready:
				return []ContextChunk{{ID: "a"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}),
		NewProvider(ProviderConfig{Name: "second"}, func(context.Context, any) ([]ContextChunk, error) {
			close(ready)
			return []ContextChunk{{ID: "b"}}, nil
		}),
		NewProvider(ProviderConfig{Name: "slow", Timeout: time.Millisecond}, func(ctx context.Context, _ any) ([]ContextChunk, error) { <-ctx.Done(); return nil, ctx.Err() }),
		InlineProvider(map[string]any{"c": "hi\x01"}),
	}, Adapter: DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
		if in.Questions["q"].Thresholds != nil || !strings.HasSuffix(in.State, "hi ") {
			t.Error(in)
		}
		return AdapterOutput{Answers: map[string]RawAnswer{"q": {Type: "noul"}}}, nil
	})}
	q := Noul("ok")
	q.Thresholds = &ThresholdsOverride{}
	req := Request{Questions: Questions{"q": q}}
	out, err := e.Decide(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	check(t, out.Metadata.StateStats.IncludedChunks, []string{"a", "b", "c"})
	check(t, out.Metadata.Warnings[0].Code, "timeout")
	b, _ := json.Marshal(trace)
	if strings.Contains(string(b), `"state":`) {
		t.Fatal(string(b))
	}
	e.Providers = e.Providers[3:]
	e.IncludeRawStateInTrace = true
	if _, err = e.Decide(t.Context(), req); err != nil || trace.State == nil {
		t.Fatal(err)
	}
}
func TestHandler(t *testing.T) {
	e := Engine{Adapter: DefineAdapter(func(ctx context.Context, in AdapterInput) (AdapterOutput, error) {
		return AdapterOutput{Answers: map[string]RawAnswer{"q": {Type: "noul"}}}, nil
	})}
	const valid = `{"questions":{"q":{"type":"noul","instructions":"x"}},"chunks":[{"id":"a","content":"b"}]}`
	for _, code := range []int{200, 400, 404, 405, 413, 422, 502, 504} {
		method, path, body := "POST", "/v1/decisions", valid
		switch code {
		case 400:
			body = "{"
		case 404:
			path = "/"
		case 405:
			method = "GET"
		case 413:
			body = strings.Repeat(" ", (4<<20)+1)
		case 422:
			body = "{}"
		case 502, 504:
			e.Providers = []Provider{NewProvider(ProviderConfig{Name: "x", Required: true}, func(context.Context, any) ([]ContextChunk, error) {
				if code == 504 {
					return nil, context.DeadlineExceeded
				}
				return nil, errors.New("bad")
			})}
		}
		w := httptest.NewRecorder()
		e.Handler().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != code || code == 405 && w.Header().Get("Allow") != "POST" || !json.Valid(w.Body.Bytes()) {
			t.Fatal(code, w)
		}
	}
}
func TestValidation(t *testing.T) {
	for _, q := range []Question{Noul(" "), Choice(map[string]string{"a": ""}), Score([]string{"a", " "}), Score(slices.Repeat([]string{"x"}, 11))} {
		_, err := (Engine{}).Decide(t.Context(), Request{Questions: Questions{"x": q}})
		if err == nil || !strings.Contains(err.Error(), "invalid_questions") {
			t.Fatal(q, err)
		}
	}
}

func TestDirectAdapterValidation(t *testing.T) {
	calls := 0
	a := DefineAdapter(func(_ context.Context, in AdapterInput) (AdapterOutput, error) {
		calls++
		if in.Questions["q"].Thresholds != nil || in.State != "a b" {
			t.Error("unsanitized adapter input")
		}
		return AdapterOutput{}, nil
	})
	if _, err := a.Decide(t.Context(), AdapterInput{}); err == nil || calls != 0 {
		t.Error("invalid batch reached adapter")
	}
	in := sample()
	in.State = "a\x00b"
	q := in.Questions["q"]
	q.Thresholds = &ThresholdsOverride{}
	in.Questions["q"] = q
	if _, err := a.Decide(t.Context(), in); err == nil || calls != 1 {
		t.Error("missing answer")
	}
}
func TestChatContent(t *testing.T) {
	for _, finish := range []string{"stop", "content_filter"} {
		url := mock(t, func(w http.ResponseWriter, r *http.Request) {
			content := "```json\n{\"answers\":{\"q\":{\"noul\":0}}}\n```"
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"finish_reason": finish, "message": object{"content": content}}}})
		})
		out, err := OpenAICompatAdapter(AdapterConfig{BaseURL: url + "/chat/completions", ResponseFormat: "json_object"}).Decide(t.Context(), sample())
		if err != nil || out.Calibrated {
			t.Fatal(err, out)
		}
		if finish == "stop" {
			check(t, out.Answers["q"], object{"type": "noul", "noul": 0})
		} else {
			check(t, out.Answers["q"].Type, "refusal")
		}
	}
}

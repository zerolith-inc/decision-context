package decisioncontext

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubMarkdown(t *testing.T) {
	responses := map[string]string{
		"":                   `{"full_name":"a/b","description":"Example","language":"Go","stargazers_count":0,"default_branch":"main","issues_url":"noise"}`,
		"/issues/1":          `{"title":"Bug","body":"Down","comments":1,"url":"noise"}`,
		"/issues/1/comments": `[{"user":{"login":"dev"},"body":"Fixed"}]`,
		"/pulls/2":           `{"title":"Fix","body":"Restart","changed_files":1,"url":"noise"}`,
		"/pulls/2/files":     `[{"filename":"x.go","status":"modified","additions":2,"deletions":1}]`,
		"/readme":            `{"content":"aGk=","encoding":"base64"}`,
	}
	base := mock(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Error(r.Header)
		}
		fmt.Fprint(w, responses[strings.TrimPrefix(r.URL.Path, "/repos/a/b")])
	})
	for suffix, want := range map[string]string{
		"":          "# a/b\n\nExample\n\n- Language: Go\n- Stars: 0\n- Default branch: main",
		"/issues/1": "# Bug\n\nDown\n\n## Comments\n\n- dev: Fixed",
		"/pull/2":   "# Fix\n\nRestart\n\n## Files\n\n- x.go (modified, +2/-1)",
		"/readme":   "hi",
	} {
		cs, err := GitHubProvider(GitHubConfig{URL: "https://github.com/a/b" + suffix, APIBaseURL: base}).Fetch(t.Context(), nil)
		if err != nil || len(cs) != 1 || cs[0].Content != want {
			t.Errorf("%s: %v %v", suffix, cs, err)
		}
	}
}
func TestSelfClosingHiddenTags(t *testing.T) {
	for _, tag := range []string{`<script src="/app.js" />`, `<STYLE media="print"/>`, `<noscript />`} {
		if got := htmlText("<html><head>" + tag + "</head><body><p>Database primary is down</p></body></html>"); got != "Database primary is down" {
			t.Errorf("%s: %q", tag, got)
		}
	}
}
func TestFilesOptionalBase(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "doc.md")
	if err := os.WriteFile(file, []byte("doc"), 0600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	for _, p := range []string{file, "../doc.md"} {
		cs, err := FilesProvider(FilesConfig{Paths: []string{p}}).Fetch(t.Context(), nil)
		if err != nil || len(cs) != 1 || cs[0].ID != "file:"+filepath.ToSlash(p) || cs[0].Content != "doc" {
			t.Errorf("%s: %v %v", p, cs, err)
		}
		if _, err := FilesProvider(FilesConfig{Paths: []string{p}, BaseDir: sub}).Fetch(t.Context(), nil); err == nil {
			t.Errorf("allowed %s", p)
		}
	}
}
func TestChatFenceCase(t *testing.T) {
	for _, lang := range []string{"JSON", "Json", "json", ""} {
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "```" + lang + "\n{}\n```"}}}})
		got, _, err := chatResponse(data, &AdapterOutput{})
		if err != nil || strings.TrimSpace(string(got)) != "{}" {
			t.Errorf("%s: %s %v", lang, got, err)
		}
	}
}
func TestInvalidAdapterAnswers(t *testing.T) {
	choice := Choice(map[string]string{"a": "", "b": ""})
	score := Score([]string{"low", "high"})
	check := func(q Question, a RawAnswer) {
		t.Helper()
		in := AdapterInput{Questions: Questions{"q": q}}
		out := AdapterOutput{Answers: map[string]RawAnswer{"q": a}}
		custom := DefineAdapter(func(context.Context, AdapterInput) (AdapterOutput, error) { return out, nil })
		if _, err := custom.Decide(t.Context(), in); err == nil {
			t.Errorf("custom accepted %+v", a)
		}
		if data, err := json.Marshal(out); err == nil && a.Type != "noul" {
			base := mock(t, func(w http.ResponseWriter, r *http.Request) { w.Write(data) })
			if _, err := TypeSafeAdapter(AdapterConfig{BaseURL: base, APIKey: "test"}).Decide(t.Context(), in); err == nil {
				t.Errorf("builtin accepted %+v", a)
			}
		}
	}
	check(choice, RawAnswer{Type: "choice", Choice: "x", Probabilities: map[string]float64{"a": 1}})
	for _, v := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1)} {
		check(Noul("ok"), RawAnswer{Type: "noul", Noul: v})
		check(score, RawAnswer{Type: "score", Score: v, Probabilities: map[string]float64{"0": 1}})
	}
	for _, q := range []Question{choice, score} {
		key := "a"
		if q.Type == "score" {
			key = "0"
		}
		a := RawAnswer{Type: q.Type, Choice: "a"}
		check(q, a)
		for _, bad := range []string{"x", "01", "2"} {
			a.Probabilities = map[string]float64{bad: 1}
			check(q, a)
		}
		for _, v := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1)} {
			a.Probabilities = map[string]float64{key: v}
			check(q, a)
			a.Probabilities = map[string]float64{key: 1}
			a.Confidence = v
			check(q, a)
			a.Confidence = 0
		}
	}
}
func TestHTTPBudgetOmission(t *testing.T) {
	h := Engine{Adapter: DefineAdapter(reviewAnswer)}.Handler()
	for budget, status := range map[string]int{`{}`: 200, `{"maxChars":0}`: 422} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/decisions", strings.NewReader(`{"questions":{"q":{"type":"noul","instructions":"ok"}},"stateBudget":`+budget+"}")))
		if w.Code != status || status == 200 && !strings.Contains(w.Body.String(), `"maxChars":24000`) {
			t.Error(w.Code, w.Body)
		}
	}
}

func TestNullProbability(t *testing.T) {
	base := mock(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"answers":{"q":{"choice":"a","probabilities":{"a":null}}}}`)
	})
	a := TypeSafeAdapter(AdapterConfig{BaseURL: base, APIKey: "test"})
	if _, err := a.Decide(t.Context(), AdapterInput{Questions: Questions{"q": Choice(map[string]string{"a": "", "b": ""})}}); err == nil {
		t.Error("accepted null probability")
	}
}

type retryableTransportErr struct{}

func (retryableTransportErr) Error() string   { return "transient failure" }
func (retryableTransportErr) Retryable() bool { return true }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBuiltinMaxRetriesZeroNoOuterRetry(t *testing.T) {
	attempts := 0
	zero := 0
	a := TypeSafeAdapter(AdapterConfig{
		BaseURL:    "https://example.invalid",
		APIKey:     "test",
		MaxRetries: &zero,
		Client: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				attempts++
				return nil, retryableTransportErr{}
			}),
		},
	})
	_, err := a.Decide(t.Context(), AdapterInput{Questions: Questions{"q": Noul("ok?")}})
	if err == nil || attempts != 1 {
		t.Fatalf("attempts=%d err=%v (want 1 attempt and error)", attempts, err)
	}
}

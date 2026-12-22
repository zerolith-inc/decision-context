package decisioncontext

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func config(c ProviderConfig, name string, d time.Duration) ProviderConfig {
	c.Name = cmp.Or(c.Name, name)
	c.Timeout = cmp.Or(c.Timeout, d)
	return c
}
func InlineProvider(data any, opts ...ProviderConfig) Provider {
	var c ProviderConfig
	if len(opts) > 0 {
		c = opts[0]
	}
	return NewProvider(config(c, "inline", time.Second), func(context.Context, any) ([]ContextChunk, error) {
		if chunks, ok := data.([]ContextChunk); ok {
			return chunks, nil
		}
		var values map[string]any
		switch v := data.(type) {
		case map[string]any:
			values = v
		case map[string]string:
			values = map[string]any{}
			for k, s := range v {
				values[k] = s
			}
		default:
			return nil, errors.New("expected chunks or a string-keyed map")
		}
		chunks := []ContextChunk{}
		for _, k := range slices.Sorted(maps.Keys(values)) {
			s, ok := values[k].(string)
			if !ok {
				b, err := json.MarshalIndent(values[k], "", "  ")
				if err != nil {
					return nil, err
				}
				s = string(b)
			}
			chunks = append(chunks, ContextChunk{ID: k, Content: s})
		}
		return chunks, nil
	})
}

type HTTPConfig struct {
	ProviderConfig
	URL, Method, Body, ID string
	Headers               map[string]string
	ExtractText           *bool
	MaxBytes              int64
	Client                *http.Client
}

func get(ctx context.Context, c HTTPConfig) ([]byte, map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, cmp.Or(c.Method, "GET"), c.URL, strings.NewReader(c.Body))
	if err != nil {
		return nil, nil, err
	}
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	if c.Client == nil {
		c.Client = http.DefaultClient
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, nil, fmt.Errorf("provider HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, cmp.Or(c.MaxBytes, 2<<20)))
	return b, map[string]string{"url": c.URL, "status": strconv.Itoa(resp.StatusCode), "content_type": resp.Header.Get("Content-Type")}, err
}
func HTTPProvider(c HTTPConfig) Provider {
	return NewProvider(config(c.ProviderConfig, "http", 5*time.Second), func(ctx context.Context, _ any) ([]ContextChunk, error) {
		b, m, err := get(ctx, c)
		if err != nil {
			return nil, err
		}
		s := strings.ToValidUTF8(string(b), "�")
		kind := strings.ToLower(m["content_type"])
		if (c.ExtractText == nil || *c.ExtractText) && (strings.Contains(kind, "text/html") || strings.Contains(kind, "application/xhtml+xml")) {
			s = htmlText(s)
		}
		return []ContextChunk{{ID: cmp.Or(c.ID, c.URL), Content: s, Metadata: m}}, nil
	})
}

// Match a complete tag before interpreting its name. Quoted attributes may
// contain both angle brackets and text that looks like another tag.
var tag = regexp.MustCompile(`(?s)<!--.*?(?:-->|$)|<[a-zA-Z/!?](?:[^"'>]|"[^"]*"|'[^']*')*>`)
var hiddenEnd = map[string]*regexp.Regexp{
	"script":   regexp.MustCompile(`(?i)</script\s*>`),
	"style":    regexp.MustCompile(`(?i)</style\s*>`),
	"noscript": regexp.MustCompile(`(?i)</noscript\s*>`),
}

func htmlText(s string) string {
	s = strings.NewReplacer("\n", " ", "\r", " ").Replace(s)
	var visible strings.Builder
	for {
		loc := tag.FindStringIndex(s)
		if loc == nil {
			visible.WriteString(s)
			break
		}
		visible.WriteString(s[:loc[0]])
		token := s[loc[0]:loc[1]]
		s = s[loc[1]:]
		if strings.HasPrefix(token, "<!--") {
			continue
		}
		name := strings.TrimPrefix(token[1:], "/")
		name = strings.ToLower(name[:strings.IndexAny(name, " />\t\f")])
		if end := hiddenEnd[name]; end != nil && token[1] != '/' && !strings.HasSuffix(token, "/>") {
			closeTag := end.FindStringIndex(s)
			if closeTag == nil {
				break
			}
			s = s[closeTag[1]:]
			continue
		}
		switch name {
		case "p", "div", "br", "hr", "h1", "h2", "h3", "h4", "h5", "h6", "li", "ol", "ul", "tr", "td", "th", "table", "section", "article", "header", "footer", "main", "pre", "blockquote", "nav", "aside", "form":
			visible.WriteByte('\n')
		}
	}
	s = html.UnescapeString(visible.String())
	var lines []string
	for line := range strings.SplitSeq(s, "\n") {
		if text := strings.Join(strings.Fields(line), " "); text != "" {
			lines = append(lines, text)
		}
	}
	return strings.Join(lines, "\n")
}

type GitHubConfig struct {
	ProviderConfig
	URL, Owner, Repo, Kind, APIBaseURL, Token string
	Number                                    int
	Client                                    *http.Client
}

func (c GitHubConfig) target() (string, string, error) {
	bad := errors.New("invalid GitHub target")
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || u.Hostname() != "github.com" {
			return "", "", bad
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 {
			return "", "", bad
		}
		c.Owner, c.Repo = parts[0], parts[1]
		if len(parts) > 2 {
			switch parts[2] {
			case "issues", "pull":
				if len(parts) < 4 {
					return "", "", bad
				}
				c.Kind = map[string]string{"issues": "issue", "pull": "pull"}[parts[2]]
				c.Number, _ = strconv.Atoi(parts[3])
			case "readme", "README.md":
				c.Kind = "readme"
			case "blob":
				if !strings.HasPrefix(strings.ToLower(parts[len(parts)-1]), "readme") {
					return "", "", bad
				}
				c.Kind = "readme"
			default:
				return "", "", bad
			}
		} else if u.Fragment == "readme" {
			c.Kind = "readme"
		}
	}
	for _, v := range []string{c.Owner, c.Repo} {
		if v == "" || v == "." || v == ".." || strings.ContainsAny(v, "/?#") {
			return "", "", bad
		}
	}
	repo := c.Owner + "/" + c.Repo
	endpoint := strings.TrimRight(cmp.Or(c.APIBaseURL, "https://api.github.com"), "/") + "/repos/" + repo
	id := "github:" + repo + "#"
	switch c.Kind {
	case "", "repo":
		return endpoint, id + "repo", nil
	case "readme":
		return endpoint + "/readme", id + "readme", nil
	case "issue", "pull":
		if c.Number < 1 {
			return "", "", bad
		}
		n := strconv.Itoa(c.Number)
		if c.Kind == "issue" {
			return endpoint + "/issues/" + n, id + "issue-" + n, nil
		}
		return endpoint + "/pulls/" + n, id + "pr-" + n, nil
	}
	return "", "", bad
}
func GitHubProvider(c GitHubConfig) Provider {
	return NewProvider(config(c.ProviderConfig, "github", 8*time.Second), func(ctx context.Context, _ any) ([]ContextChunk, error) {
		endpoint, id, err := c.target()
		if err != nil {
			return nil, err
		}
		h := map[string]string{"Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28", "User-Agent": "decision-context/0.1"}
		if token := cmp.Or(c.Token, os.Getenv("GITHUB_TOKEN")); token != "" {
			h["Authorization"] = "Bearer " + token
		}
		fetch := func(suffix string, dest any) error {
			b, _, err := get(ctx, HTTPConfig{URL: endpoint + suffix, Headers: h, Client: c.Client})
			if err != nil {
				return err
			}
			return json.Unmarshal(b, dest)
		}
		var content strings.Builder
		switch {
		case strings.HasSuffix(id, "#readme"):
			var file struct{ Content, Encoding string }
			if err := fetch("", &file); err != nil {
				return nil, err
			}
			if file.Encoding == "base64" {
				b, err := base64.StdEncoding.DecodeString(file.Content)
				if err != nil {
					return nil, err
				}
				content.Write(b)
			} else {
				content.WriteString(file.Content)
			}
		case strings.HasSuffix(id, "#repo"):
			var repo struct {
				FullName              string `json:"full_name"`
				Description, Language string
				Stars                 *int   `json:"stargazers_count"`
				Branch                string `json:"default_branch"`
			}
			if err := fetch("", &repo); err != nil {
				return nil, err
			}
			fmt.Fprintf(&content, "# %s", repo.FullName)
			if repo.Description != "" {
				fmt.Fprintf(&content, "\n\n%s", repo.Description)
			}
			var fields []string
			if repo.Language != "" {
				fields = append(fields, "Language: "+repo.Language)
			}
			if repo.Stars != nil {
				fields = append(fields, "Stars: "+strconv.Itoa(*repo.Stars))
			}
			if repo.Branch != "" {
				fields = append(fields, "Default branch: "+repo.Branch)
			}
			if len(fields) > 0 {
				content.WriteString("\n\n- " + strings.Join(fields, "\n- "))
			}
		default:
			var item struct {
				Title, Body  string
				Comments     int
				ChangedFiles int `json:"changed_files"`
			}
			if err := fetch("", &item); err != nil {
				return nil, err
			}
			fmt.Fprintf(&content, "# %s\n\n%s", item.Title, item.Body)
			if strings.Contains(id, "#issue-") && item.Comments > 0 {
				var comments []struct {
					User struct{ Login string }
					Body string
				}
				if err := fetch("/comments", &comments); err != nil {
					return nil, err
				}
				if len(comments) > 0 {
					content.WriteString("\n\n## Comments\n")
				}
				for _, comment := range comments {
					fmt.Fprintf(&content, "\n- %s: %s", comment.User.Login, comment.Body)
				}
			}
			if strings.Contains(id, "#pr-") && item.ChangedFiles > 0 {
				var files []struct {
					Filename, Status     string
					Additions, Deletions int
				}
				if err := fetch("/files", &files); err != nil {
					return nil, err
				}
				if len(files) > 0 {
					content.WriteString("\n\n## Files\n")
				}
				for _, file := range files {
					fmt.Fprintf(&content, "\n- %s (%s, +%d/-%d)", file.Filename, file.Status, file.Additions, file.Deletions)
				}
			}
		}
		return []ContextChunk{{ID: id, Content: content.String()}}, nil
	})
}

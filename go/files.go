package decisioncontext

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type FilesConfig struct {
	ProviderConfig
	Paths           []string
	BaseDir         string
	MaxBytesPerFile int64
}

// A double star matches zero or more complete path segments.
func match(parts, names []string) bool {
	reachable := make([]bool, len(names)+1)
	reachable[0] = true
	for _, part := range parts {
		if part == "**" {
			for i := range names {
				reachable[i+1] = reachable[i+1] || reachable[i]
			}
			continue
		}
		for i := len(names) - 1; i >= 0; i-- {
			ok, _ := path.Match(part, names[i])
			reachable[i+1] = reachable[i] && ok
		}
		reachable[0] = false
	}
	return reachable[len(names)]
}
func expand(ctx context.Context, base fs.FS, pattern string, paths map[string]bool) error {
	if !strings.ContainsAny(pattern, "*?[") {
		paths[pattern] = true
		return nil
	}
	if !strings.Contains(pattern, "**") {
		names, err := fs.Glob(base, pattern)
		if err != nil {
			return err
		}
		for _, name := range names {
			paths[name] = true
		}
		return nil
	}
	parts := strings.Split(pattern, "/")
	for _, p := range parts {
		if _, err := path.Match(p, ""); err != nil {
			return err
		}
	}
	prefix := path.Dir(pattern[:strings.IndexAny(pattern, "*?[")])
	return fs.WalkDir(base, prefix, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && match(parts, strings.Split(name, "/")) {
			paths[name] = true
		}
		return ctx.Err()
	})
}
func FilesProvider(c FilesConfig) Provider {
	return NewProvider(config(c.ProviderConfig, "files", 5*time.Second), func(ctx context.Context, _ any) ([]ContextChunk, error) {
		stat, open := os.Stat, os.Open
		base := os.DirFS(".")
		if c.BaseDir != "" {
			root, err := os.OpenRoot(c.BaseDir)
			if err != nil {
				return nil, err
			}
			defer root.Close()
			stat, open, base = root.Stat, root.Open, root.FS()
		}
		paths := map[string]bool{}
		for _, p := range c.Paths {
			if (c.BaseDir != "" || strings.ContainsAny(p, "*?[")) && !filepath.IsLocal(p) {
				return nil, fmt.Errorf("path outside base directory: %s", p)
			}
			if err := expand(ctx, base, filepath.ToSlash(filepath.Clean(p)), paths); err != nil {
				return nil, err
			}
		}
		chunks := []ContextChunk{}
		for _, name := range slices.Sorted(maps.Keys(paths)) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			info, err := stat(name)
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			f, err := open(name)
			if err != nil {
				return nil, err
			}
			b, err := io.ReadAll(io.LimitReader(f, cmp.Or(c.MaxBytesPerFile, 512<<10)))
			f.Close()
			if err != nil {
				return nil, err
			}
			if bytes.IndexByte(b, 0) >= 0 {
				continue
			}
			if len(b) > 0 {
				i := len(b) - 1
				for i > 0 && !utf8.RuneStart(b[i]) {
					i--
				}
				if !utf8.FullRune(b[i:]) {
					b = b[:i]
				}
			}
			chunks = append(chunks, ContextChunk{ID: "file:" + name, Content: strings.ToValidUTF8(string(b), "�"), Metadata: map[string]string{"path": name}})
		}
		return chunks, nil
	})
}

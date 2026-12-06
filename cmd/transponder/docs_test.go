package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// docsWithConfig are the pages whose YAML examples are transponder config files.
var docsWithConfig = []string{"../../README.md", "../../docs/configuration.md", "../../docs/self-hosting.md"}

// otherFile names the file an example is for on its first line, such as "# prometheus.yml" for a
// Prometheus scrape config. Only examples for transponder's own file are loaded.
var otherFile = regexp.MustCompile(`^# ([a-z]+)\.ya?ml\b`)

func otherProgram(body string) bool {
	m := otherFile.FindStringSubmatch(body)
	return m != nil && m[1] != "transponder"
}

var envName = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

type yamlExample struct {
	line int
	body string
}

func yamlExamples(t *testing.T, path string) []yamlExample {
	t.Helper()
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	out, err := parseYAMLExamples(f)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return out
}

// parseYAMLExamples returns the yaml code blocks of a Markdown page, leaving out those for other
// programs.
func parseYAMLExamples(r io.Reader) ([]yamlExample, error) {
	var out []yamlExample
	var cur *yamlExample
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		switch {
		case cur == nil && strings.TrimSpace(line) == "```yaml":
			cur = &yamlExample{line: n + 1}
		case cur != nil && strings.TrimSpace(line) == "```":
			if !otherProgram(cur.body) {
				out = append(out, *cur)
			}
			cur = nil
		case cur != nil:
			cur.body += line + "\n"
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	// A block never closed would be skipped silently, though GitHub still shows it.
	if cur != nil {
		return nil, fmt.Errorf("the yaml block opened on line %d is never closed", cur.line-1)
	}
	return out, nil
}

func TestParseYAMLExamples(t *testing.T) {
	tests := []struct {
		name    string
		page    string
		want    []yamlExample
		wantErr string
	}{
		{
			name: "closed block",
			page: "text\n```yaml\nlog_level: debug\n```\n",
			want: []yamlExample{{line: 3, body: "log_level: debug\n"}},
		},
		{
			name:    "block left open at the end",
			page:    "text\n```yaml\nlog_level: debug\n",
			wantErr: "the yaml block opened on line 2 is never closed",
		},
		{
			name: "block for another program",
			page: "```yaml\n# prometheus.yml\nscrape_configs: []\n```\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseYAMLExamples(strings.NewReader(tt.page))
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestDocsConfigExamples runs every config example in the docs through --config-test, with the
// variables it names set, so an example cannot drift from what transponder accepts.
func TestDocsConfigExamples(t *testing.T) {
	for _, doc := range docsWithConfig {
		examples := yamlExamples(t, doc)
		if len(examples) == 0 {
			t.Fatalf("%s has no YAML examples", doc)
		}
		for _, ex := range examples {
			t.Run(fmt.Sprintf("%s:%d", filepath.Base(doc), ex.line), func(t *testing.T) {
				for _, m := range envName.FindAllStringSubmatch(ex.body, -1) {
					t.Setenv(m[1], "placeholder")
				}
				path := filepath.Join(t.TempDir(), "transponder.yaml")
				if err := os.WriteFile(path, []byte(ex.body), 0o600); err != nil {
					t.Fatal(err)
				}
				var stdout, stderr bytes.Buffer
				if code := run([]string{"--config-test", "--config", path}, &stdout, &stderr); code != 0 {
					t.Fatalf("%s:%d does not load: %s", doc, ex.line, stderr.String())
				}
			})
		}
	}
}

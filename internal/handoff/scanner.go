package handoff

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// SecretFinding describes one potential secret detected before upload.
// Snippet is always redacted so warning logs never echo the full secret.
type SecretFinding struct {
	Path    string `json:"path"`
	Rule    string `json:"rule"`
	Line    int    `json:"line,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

type secretRule struct {
	name string
	re   *regexp.Regexp
}

var contentSecretRules = []secretRule{
	{name: "private-key-pem", re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)},
	{name: "aws-access-key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{name: "github-token", re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{36,}|github_pat_[A-Za-z0-9_]{22,})\b`)},
	{name: "anthropic-api-key", re: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`)},
	{name: "openai-api-key", re: regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{32,}\b`)},
	{name: "slack-token", re: regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
	{name: "google-api-key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{name: "agentgate-channel-token", re: regexp.MustCompile(`\bagch_[A-Za-z0-9_-]{32,}\b`)},
	{name: "sensitive-env-assignment", re: regexp.MustCompile(`(?i)\b(?:AGENTGATE_PASSPHRASE|AGENTGATE_MASTER_PASSPHRASE|AGENTGATE_OWNER_KEY|AGENTGATE_SESSION_SECRET|AGENTGATE_CHANNEL_TOKEN|AWS_SECRET_ACCESS_KEY|CLOUDFLARE_API_TOKEN)\s*[:=]\s*["']?[^\s"']{8,}`)},
}

var allowedEnvTemplates = map[string]bool{
	".env.example":  true,
	".env.sample":   true,
	".env.template": true,
	".env.dist":     true,
}

// isSensitiveFilename reports whether a path's basename indicates a credential
// or private key file that should not be accidentally handed off.
func isSensitiveFilename(relPath string) (string, bool) {
	base := strings.ToLower(path.Base(relPath))
	if base == ".env" || (strings.HasPrefix(base, ".env.") && !allowedEnvTemplates[base]) {
		return "sensitive-env-file", true
	}
	switch base {
	case "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa", "credentials.json", ".npmrc", ".pypirc", ".netrc", "identity.json":
		return "sensitive-credential-file", true
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".pem", ".key", ".p12", ".pfx", ".jks":
		return "sensitive-key-extension", true
	}
	return "", false
}

func redactMatch(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 8 {
		return "[REDACTED]"
	}
	return s[:4] + "…" + s[len(s)-4:]
}

// ScanFiles inspects candidate handoff files for sensitive filenames and
// high-signal secret patterns. Binary (base64) files are checked by filename only.
func ScanFiles(files []File) []SecretFinding {
	var findings []SecretFinding
	for _, f := range files {
		if rule, bad := isSensitiveFilename(f.Title); bad {
			findings = append(findings, SecretFinding{
				Path:    f.Title,
				Rule:    rule,
				Snippet: path.Base(f.Title),
			})
		}
		if f.Encoding == "base64" {
			continue
		}
		lines := strings.Split(f.Content, "\n")
		for idx, line := range lines {
			for _, r := range contentSecretRules {
				if m := r.re.FindString(line); m != "" {
					findings = append(findings, SecretFinding{
						Path:    f.Title,
						Rule:    r.name,
						Line:    idx + 1,
						Snippet: redactMatch(m),
					})
					break // one finding per line is enough
				}
			}
		}
	}
	return findings
}

// IgnoreMatcher evaluates simple .agentgateignore patterns (comments starting
// with '#', directory prefixes ending in '/', and path/basename globs).
type IgnoreMatcher struct {
	patterns []string
}

// LoadIgnoreFile reads .agentgateignore from dir if present. Missing files
// return an empty matcher with no error.
func LoadIgnoreFile(dir string) (*IgnoreMatcher, error) {
	p := filepath.Join(dir, ".agentgateignore")
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &IgnoreMatcher{}, nil
		}
		return nil, err
	}
	defer f.Close()

	var patterns []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		patterns = append(patterns, filepath.ToSlash(line))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return &IgnoreMatcher{patterns: patterns}, nil
}

// Match reports whether slash-separated relPath should be ignored.
func (m *IgnoreMatcher) Match(relPath string) bool {
	if m == nil || len(m.patterns) == 0 {
		return false
	}
	relPath = strings.TrimPrefix(path.Clean(filepath.ToSlash(relPath)), "./")
	base := path.Base(relPath)
	for _, pat := range m.patterns {
		if strings.HasSuffix(pat, "/") {
			dir := strings.TrimSuffix(pat, "/")
			if relPath == dir || strings.HasPrefix(relPath, dir+"/") {
				return true
			}
			continue
		}
		if strings.Contains(pat, "/") {
			if ok, _ := path.Match(pat, relPath); ok {
				return true
			}
			continue
		}
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
		// Also match any parent path component equal to pat.
		for _, seg := range strings.Split(relPath, "/") {
			if ok, _ := path.Match(pat, seg); ok {
				return true
			}
		}
	}
	return false
}

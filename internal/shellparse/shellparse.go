// Package shellparse decomposes shell commands into execution steps, program/subcommand pairs,
// and package-install / download events.
package shellparse

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

const (
	subMark  = "$(…)"
	maxParts = 60
	maxDepth = 3
)

var (
	// here-string(<<<) is not a heredoc; use lookbehind/lookahead + backreference via regexp2.
	heredocRe   = regexp2.MustCompile(`(?<!<)<<(?!<)-?\s*\\?(['"]?)([A-Za-z_][A-Za-z0-9_]*)\1`, 0)
	envAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	redirectRe  = regexp.MustCompile(`(?s)^(?:\d*(?:>>?|<)|&>>?)(.*)$`)
	psAssignRe  = regexp.MustCompile(`(?s)^\$[A-Za-z_][\w:.]*(?:\[[^\]]*\])?\+?=(.*)$`)
	psExprRe    = regexp.MustCompile(`^\$[A-Za-z_{][\w}]*[.:\[]`)
	timeoutDur  = regexp.MustCompile(`^\d+(\.\d+)?[smhd]?$`)
	ctrlCallRe  = regexp.MustCompile(`^(?:foreach|for|if|while|switch|catch|param)\(`)
	pipNumRe    = regexp.MustCompile(`^pip[0-9.]+$`)
	pipModRe    = regexp.MustCompile(`^pip[0-9.]*$`)
	pythonNumRe = regexp.MustCompile(`^python[0-9.]*$`)
	shellCRe    = regexp.MustCompile(`^-[a-zA-Z]*c$`)
	stdoutRedir = regexp.MustCompile(`^1?>>?(.*)$`)
	curlORe     = regexp.MustCompile(`^-[a-zA-Z]*O[a-zA-Z]*$`)
	curlSmallOR = regexp.MustCompile(`^-[a-zA-Z]*o$`)
	wgetShortOR = regexp.MustCompile(`^-[a-zA-Z]*O(.*)$`)
	wgetLongOR  = regexp.MustCompile(`^--output-document(?:=(.*))?$`)
	urlSchemeRe = regexp.MustCompile(`^(https?|ftp)://`)
	exeSuffixRe = regexp.MustCompile(`(?i)\.exe$`)

	pipVerRe = regexp.MustCompile(`^([A-Za-z0-9_.\-\[\],]+)\s*((?:==|>=|<=|~=|!=|>|<|=).+)?$`)
	npmVerRe = regexp.MustCompile(`^(@?[^@]+)@(.+)$`)

	wrappers = toSet(
		"sudo", "env", "timeout", "nice", "nohup", "time", "command",
		"exec", "stdbuf", "ionice", "doas", "builtin", "wsl",
	)
	wrapperArgOpts = map[string]map[string]bool{
		"sudo":    toSet("-u", "-g", "-C", "-D", "-h", "-p", "-U"),
		"timeout": toSet("-s", "-k", "--signal", "--kill-after"),
		"nice":    toSet("-n"),
		"env":     toSet("-u", "-C", "-S"),
		"ionice":  toSet("-c", "-n"),
		"stdbuf":  toSet("-i", "-o", "-e"),
		"wsl":     toSet("-d", "--distribution", "-u", "--user", "--cd"),
	}
	shells      = toSet("bash", "sh", "zsh", "dash", "ash", "ksh")
	nonCommands = toSet("for", "case", "esac", "done", "fi", "}", "function", "in", "catch", "finally", "foreach", "param")
	subcmdTools = toSet(
		"git", "docker", "podman", "kubectl", "helm", "npm", "pnpm", "yarn", "bun", "pip", "pip3", "uv", "apt",
		"apt-get", "dnf", "yum", "apk", "brew", "snap", "systemctl", "journalctl", "cargo", "go", "gh", "tailscale",
		"conda", "mamba", "pipx", "poetry", "gem", "deno", "make", "terraform", "gcloud", "aws", "az", "codex", "docker-compose",
		"claude", "litellm", "ollama", "hf", "huggingface-cli", "nvidia-smi", "psql", "redis-cli", "ssh", "scp",
	)
	noSubTools     = toSet("ssh", "scp", "psql", "redis-cli", "nvidia-smi", "journalctl", "make")
	gitArgOpts     = toSet("-C", "-c", "--git-dir", "--work-tree", "--namespace")
	dockerArgOpts  = toSet("-H", "--host", "--context", "-c", "--config", "-l", "--log-level")
	composeArgOpts = toSet("-f", "--file", "-p", "--project-name", "--profile", "--env-file")
	segmentNoise   = toSet("(", ")", "{", "}", "then", "do", "done", "fi", "else", "esac")
	pipArgOpts     = toSet(
		"-r", "--requirement", "-c", "--constraint", "-i", "--index-url", "--extra-index-url", "-t", "--target",
		"--prefix", "-f", "--find-links", "--root", "--python", "-p", "--trusted-host", "--platform", "--python-version",
		"--only-binary", "--no-binary", "-e", "--editable", "--cache-dir",
	)
	npmArgOpts  = toSet("--registry", "--prefix", "-w", "--workspace", "--tag", "--cache")
	aptArgOpts  = toSet("-o", "-t", "--target-release", "-c")
	nullTargets = toSet("", "-", "/dev/null", "NUL", "nul", "$null")
)

func toSet(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

// Install represents an extracted package installation, image pull, repo clone, or file download.
type Install struct {
	Manager string  `json:"manager"`
	Action  string  `json:"action"`
	Package string  `json:"package"`
	Version *string `json:"version"`
	Scope   *string `json:"scope"`
}

// Part represents one decomposed command step.
type Part struct {
	Seq        int       `json:"seq"`
	Program    string    `json:"program"`
	Subcommand *string   `json:"subcommand"`
	Segment    string    `json:"segment"`
	Installs   []Install `json:"installs"`
}

// StripHeredocs removes heredoc bodies while preserving here-strings (<<<).
func StripHeredocs(cmd string) string {
	lines := strings.Split(strings.ReplaceAll(cmd, "\\\n", " "), "\n")
	out := make([]string, 0, len(lines))
	i := 0
	for i < len(lines) {
		line := lines[i]
		out = append(out, line)
		var tags []string
		m, err := heredocRe.FindStringMatch(line)
		for err == nil && m != nil {
			if g := m.GroupByNumber(2); g != nil {
				tags = append(tags, g.String())
			}
			m, err = heredocRe.FindNextMatch(m)
		}
		i++
		for _, tag := range tags {
			for i < len(lines) && strings.TrimSpace(lines[i]) != tag {
				i++
			}
			i++
		}
	}
	return strings.Join(out, "\n")
}

func advanceEscape(s string, j int) int {
	if j+1 >= len(s) {
		return len(s)
	}
	_, w := utf8.DecodeRuneInString(s[j+1:])
	return j + 1 + w
}

func skipSq(s string, i int) int {
	j := strings.IndexByte(s[i+1:], '\'')
	if j < 0 {
		return len(s)
	}
	return i + 1 + j + 1
}

func skipBt(s string, i int) int {
	j := i + 1
	for j < len(s) {
		if s[j] == '\\' {
			j = advanceEscape(s, j)
			continue
		}
		if s[j] == '`' {
			return j + 1
		}
		j++
	}
	return len(s)
}

func skipDq(s string, i int) int {
	j := i + 1
	for j < len(s) {
		c := s[j]
		if c == '\\' {
			j = advanceEscape(s, j)
			continue
		}
		if c == '"' {
			return j + 1
		}
		if strings.HasPrefix(s[j:], "$(") {
			j = skipSub(s, j)
			continue
		}
		if c == '`' {
			j = skipBt(s, j)
			continue
		}
		j++
	}
	return len(s)
}

func skipSub(s string, i int) int {
	j := i + 2
	depth := 1
	for j < len(s) {
		c := s[j]
		if c == '\\' {
			j = advanceEscape(s, j)
			continue
		}
		if c == '\'' {
			j = skipSq(s, j)
			continue
		}
		if c == '"' {
			j = skipDq(s, j)
			continue
		}
		if c == '`' {
			j = skipBt(s, j)
			continue
		}
		if strings.HasPrefix(s[j:], "$(") {
			j = skipSub(s, j)
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				return j + 1
			}
		}
		j++
	}
	return len(s)
}

func skipQuoted(s string, i int) (int, bool) {
	switch s[i] {
	case '\'':
		return skipSq(s, i), true
	case '"':
		return skipDq(s, i), true
	case '`':
		return skipBt(s, i), true
	}
	if strings.HasPrefix(s[i:], "$(") {
		return skipSub(s, i), true
	}
	return 0, false
}

// SplitSegments splits cmd by &&, ||, ;, |, &, and newlines outside quotes/substitutions.
func SplitSegments(cmd string) []string {
	if cmd == "" {
		return nil
	}
	s := StripHeredocs(cmd)
	segs := make([]string, 0)
	var buf strings.Builder
	flush := func() {
		segs = append(segs, buf.String())
		buf.Reset()
	}
	i := 0
	for i < len(s) {
		c := s[i]
		if j, ok := skipQuoted(s, i); ok {
			buf.WriteString(s[i:j])
			i = j
			continue
		}
		if c == '\\' && i+1 < len(s) {
			j := advanceEscape(s, i)
			buf.WriteString(s[i:j])
			i = j
			continue
		}
		if strings.HasPrefix(s[i:], "&&") || strings.HasPrefix(s[i:], "||") {
			flush()
			i += 2
			continue
		}
		if c == ';' || c == '|' || c == '\n' ||
			(c == '&' && !strings.HasPrefix(s[i:], "&>") && !(i > 0 && (s[i-1] == '<' || s[i-1] == '>'))) {
			flush()
			i++
			continue
		}
		if c == '#' {
			b := buf.String()
			if b == "" || b[len(b)-1] == ' ' || b[len(b)-1] == '\t' {
				for i < len(s) && s[i] != '\n' {
					i++
				}
				continue
			}
		}
		buf.WriteByte(c)
		i++
	}
	flush()

	out := make([]string, 0, len(segs))
	for _, x := range segs {
		t := strings.TrimSpace(x)
		if t != "" && !segmentNoise[t] {
			out = append(out, t)
		}
	}
	return out
}

// SplitSubs replaces $(...) and `...` substitutions (except $((...)) arithmetic) with a placeholder
// and returns the masked segment along with extracted inner commands.
func SplitSubs(seg string) (string, []string) {
	var out strings.Builder
	var subs []string
	i := 0
	inDq := false
	for i < len(seg) {
		c := seg[i]
		if c == '\\' && i+1 < len(seg) {
			j := advanceEscape(seg, i)
			out.WriteString(seg[i:j])
			i = j
			continue
		}
		if c == '\'' && !inDq {
			j := skipSq(seg, i)
			out.WriteString(seg[i:j])
			i = j
			continue
		}
		if c == '"' {
			inDq = !inDq
			out.WriteByte(c)
			i++
			continue
		}
		if strings.HasPrefix(seg[i:], "$(") {
			j := skipSub(seg, i)
			if !strings.HasPrefix(seg[i:], "$((") {
				var inner string
				if j-1 > i && j-1 < len(seg) && seg[j-1] == ')' {
					inner = seg[i+2 : j-1]
				} else if j > i+2 && seg[j-1] == ')' {
					inner = seg[i+2 : j-1]
				} else {
					inner = seg[i+2 : j]
				}
				if strings.TrimSpace(inner) != "" {
					subs = append(subs, inner)
				}
			}
			out.WriteString(subMark)
			i = j
			continue
		}
		if c == '`' {
			j := skipBt(seg, i)
			var inner string
			if j-1 > i && seg[j-1] == '`' {
				inner = seg[i+1 : j-1]
			} else {
				inner = seg[i+1 : j]
			}
			if strings.TrimSpace(inner) != "" {
				subs = append(subs, inner)
			}
			out.WriteString(subMark)
			i = j
			continue
		}
		out.WriteByte(c)
		i++
	}
	return out.String(), subs
}

var errUnbalancedQuote = errors.New("no closing quotation")

// shlexSplit matches Python shlex.split(seg, posix=True) (comments=False, whitespace_split=True).
func shlexSplit(s string) ([]string, error) {
	var toks []string
	var cur strings.Builder
	state := byte(' ') // ' ' = whitespace, 'a' = word, '\'' = single quote, '"' = double quote
	quoted := false
	i := 0
	for i < len(s) {
		r, w := utf8.DecodeRuneInString(s[i:])
		switch state {
		case ' ':
			if unicode.IsSpace(r) {
				i += w
				continue
			}
			if r == '\\' {
				i += w
				if i >= len(s) {
					return nil, errUnbalancedQuote
				}
				nr, nw := utf8.DecodeRuneInString(s[i:])
				cur.WriteRune(nr)
				state = 'a'
				i += nw
				continue
			}
			if r == '\'' || r == '"' {
				state = byte(r)
				quoted = true
				i += w
				continue
			}
			cur.WriteRune(r)
			state = 'a'
			i += w
		case 'a':
			if unicode.IsSpace(r) {
				toks = append(toks, cur.String())
				cur.Reset()
				state = ' '
				quoted = false
				i += w
				continue
			}
			if r == '\\' {
				i += w
				if i >= len(s) {
					return nil, errUnbalancedQuote
				}
				nr, nw := utf8.DecodeRuneInString(s[i:])
				cur.WriteRune(nr)
				i += nw
				continue
			}
			if r == '\'' || r == '"' {
				state = byte(r)
				quoted = true
				i += w
				continue
			}
			cur.WriteRune(r)
			i += w
		case '\'':
			if r == '\'' {
				state = 'a'
				i += w
				continue
			}
			cur.WriteRune(r)
			i += w
		case '"':
			if r == '"' {
				state = 'a'
				i += w
				continue
			}
			if r == '\\' {
				i += w
				if i >= len(s) {
					return nil, errUnbalancedQuote
				}
				nr, nw := utf8.DecodeRuneInString(s[i:])
				if nr != '"' && nr != '\\' {
					cur.WriteByte('\\')
				}
				cur.WriteRune(nr)
				i += nw
				continue
			}
			cur.WriteRune(r)
			i += w
		}
	}
	if state == '\'' || state == '"' {
		return nil, errUnbalancedQuote
	}
	if state == 'a' || quoted {
		toks = append(toks, cur.String())
	}
	return toks, nil
}

func tokens(seg string) []string {
	toks, err := shlexSplit(seg)
	if err != nil {
		return strings.Fields(seg)
	}
	return toks
}

func progName(head string) string {
	base := head
	if !strings.HasPrefix(head, "$") && !strings.HasPrefix(head, "`") {
		if idx := strings.LastIndexAny(head, `/\`); idx >= 0 {
			base = head[idx+1:]
		}
	}
	return exeSuffixRe.ReplaceAllString(base, "")
}

func coreTokens(toks []string) []string {
	t := make([]string, len(toks))
	copy(t, toks)
	wrapper := ""
	for len(t) > 0 {
		head := t[0]
		switch head {
		case "(", "{", "!", "then", "do", "else", "elif", "if", "while", "until", "try":
			t = t[1:]
			continue
		}
		if len(head) > 2 && strings.HasSuffix(head, "()") {
			t = t[1:]
			continue
		}
		if len(t) > 1 && (t[1] == "()" || head == "function") {
			t = t[2:]
			continue
		}
		if strings.HasPrefix(head, "(") && len(head) > 1 {
			t[0] = strings.TrimLeft(head, "(")
			continue
		}
		if envAssignRe.MatchString(head) {
			t = t[1:]
			continue
		}
		if m := redirectRe.FindStringSubmatch(head); m != nil && !strings.HasPrefix(m[1], "(") {
			if m[1] != "" || len(t) < 2 {
				t = t[1:]
			} else {
				t = t[2:]
			}
			continue
		}
		if m := psAssignRe.FindStringSubmatch(head); m != nil {
			rest := strings.TrimLeft(m[1], "(@")
			if rest != "" {
				t[0] = rest
			} else {
				t = t[1:]
			}
			continue
		}
		if strings.HasPrefix(head, "$") && len(t) > 1 && (t[1] == "=" || t[1] == "+=") {
			t = t[2:]
			continue
		}
		base := progName(head)
		if wrappers[base] {
			if base == "command" && len(t) > 1 && (t[1] == "-v" || t[1] == "-V") {
				out := make([]string, 0, len(t))
				out = append(out, "command")
				out = append(out, t[1:]...)
				return out
			}
			wrapper = base
			t = t[1:]
			argOpts := wrapperArgOpts[base]
			for len(t) > 0 && (strings.HasPrefix(t[0], "-") || (base == "env" && envAssignRe.MatchString(t[0]))) {
				o := t[0]
				t = t[1:]
				if argOpts[o] && len(t) > 0 {
					t = t[1:]
				}
			}
			if base == "timeout" && len(t) > 0 && timeoutDur.MatchString(t[0]) {
				t = t[1:]
			}
			continue
		}
		break
	}
	if len(t) > 0 || wrapper == "" {
		return t
	}
	return []string{wrapper}
}

func firstArg(rest []string, argOpts map[string]bool) (string, []string) {
	i := 0
	for i < len(rest) {
		x := rest[i]
		if strings.HasPrefix(x, "-") {
			if argOpts[x] && !strings.Contains(x, "=") {
				i += 2
			} else {
				i++
			}
			continue
		}
		return x, rest[i+1:]
	}
	return "", nil
}

func parseSegment(seg string) (string, *string, []string, bool) {
	toks := tokens(seg)
	extra := strings.Count(seg, ")") - strings.Count(seg, "(")
	for extra > 0 && len(toks) > 0 && strings.HasSuffix(toks[len(toks)-1], ")") {
		last := toks[len(toks)-1]
		toks[len(toks)-1] = last[:len(last)-1]
		extra--
		if toks[len(toks)-1] == "" {
			toks = toks[:len(toks)-1]
		}
	}
	t := coreTokens(toks)
	if len(t) == 0 {
		return "", nil, nil, false
	}
	head := t[0]
	prog := progName(head)
	rest := t[1:]
	low := strings.ToLower(prog)
	if nonCommands[prog] || strings.HasSuffix(prog, "()") ||
		ctrlCallRe.MatchString(low) || psExprRe.MatchString(head) {
		return "", nil, nil, false
	}
	if prog == "" || strings.HasPrefix(prog, "$") || strings.HasPrefix(prog, "`") ||
		prog == "[" || prog == "[[" || prog == "test" || prog == "true" || prog == "false" || prog == ":" {
		if prog == "true" || prog == "false" || prog == ":" {
			return "", nil, nil, false
		}
		if prog == "" {
			prog = "?"
		}
		return prog, nil, rest, true
	}
	if pipNumRe.MatchString(prog) {
		prog = "pip"
	}
	var sub *string
	if pythonNumRe.MatchString(prog) && len(rest) >= 2 && rest[0] == "-m" {
		mod := rest[1]
		if pipModRe.MatchString(mod) {
			mod = "pip"
		}
		if subcmdTools[mod] {
			prog = mod
			rest = rest[2:]
		} else {
			s := clipRunes("-m "+mod, 40)
			return prog, &s, rest, true
		}
	}
	if subcmdTools[prog] && !noSubTools[prog] {
		var opts map[string]bool
		switch prog {
		case "git":
			opts = gitArgOpts
		case "docker", "podman":
			opts = dockerArgOpts
		case "docker-compose":
			opts = composeArgOpts
		}
		s1, after := firstArg(rest, opts)
		if s1 != "" {
			if (prog == "docker" || prog == "podman") && s1 == "compose" {
				s2, _ := firstArg(after, composeArgOpts)
				if s2 != "" {
					s1 = "compose " + s2
				}
			} else if (prog == "uv" && (s1 == "pip" || s1 == "tool")) || (prog == "yarn" && s1 == "global") {
				s2, _ := firstArg(after, nil)
				if s2 != "" {
					s1 = s1 + " " + s2
				}
			}
			s1 = clipRunes(s1, 40)
			sub = &s1
		}
	}
	return prog, sub, rest, true
}

func shellInline(prog string, rest []string) string {
	if !shells[prog] {
		return ""
	}
	for k, x := range rest {
		if shellCRe.MatchString(x) {
			if k+1 < len(rest) {
				return rest[k+1]
			}
			return ""
		}
		if !strings.HasPrefix(x, "-") {
			return ""
		}
	}
	return ""
}

func extractPkgs(rest []string, argOpts map[string]bool, keepFiles ...string) []string {
	keep := toSet(keepFiles...)
	out := make([]string, 0)
	i := 0
	for i < len(rest) {
		x := rest[i]
		if strings.HasPrefix(x, "-") {
			name, eqVal, hasEq := strings.Cut(x, "=")
			var val string
			if hasEq {
				val = eqVal
			} else if i+1 < len(rest) && argOpts[name] {
				val = rest[i+1]
			}
			if keep[name] && val != "" {
				out = append(out, name+" "+val)
			}
			if hasEq || !argOpts[name] {
				i++
			} else {
				i += 2
			}
			continue
		}
		if x == ">" || x == ">>" || x == "2>" || x == "2>&1" || x == "<" ||
			strings.HasPrefix(x, ">") || strings.HasPrefix(x, "2>") || strings.HasPrefix(x, "<") {
			break
		}
		out = append(out, x)
		i++
	}
	return out
}

func splitVer(mgr, spec string) (string, *string) {
	switch mgr {
	case "pip", "uv", "pipx", "poetry", "conda":
		if m := pipVerRe.FindStringSubmatch(spec); m != nil {
			if m[2] != "" {
				v := m[2]
				return m[1], &v
			}
			return m[1], nil
		}
	case "npm", "pnpm", "yarn", "bun", "npx":
		if m := npmVerRe.FindStringSubmatch(spec); m != nil {
			v := m[2]
			return m[1], &v
		}
	case "apt", "apt-get", "dnf", "yum", "apk":
		if a, b, ok := strings.Cut(spec, "="); ok {
			return a, &b
		}
	case "go", "cargo":
		if idx := strings.LastIndex(spec, "@"); idx >= 0 {
			v := spec[idx+1:]
			return spec[:idx], &v
		}
	case "docker", "podman", "ollama":
		slashIdx := strings.LastIndex(spec, "/")
		tail := spec[slashIdx+1:]
		if (mgr == "docker" || mgr == "podman") && strings.Contains(tail, "@") {
			if idx := strings.LastIndex(spec, "@"); idx >= 0 {
				v := spec[idx+1:]
				return spec[:idx], &v
			}
		}
		if strings.Contains(tail, ":") {
			if idx := strings.LastIndex(spec, ":"); idx >= 0 {
				v := spec[idx+1:]
				return spec[:idx], &v
			}
		}
	}
	return spec, nil
}

func stdoutFile(rest []string) string {
	for k, x := range rest {
		m := stdoutRedir.FindStringSubmatch(x)
		if m != nil && !strings.HasPrefix(m[1], "&") {
			tgt := m[1]
			if tgt == "" && k+1 < len(rest) {
				tgt = rest[k+1]
			}
			if !nullTargets[tgt] {
				return tgt
			}
			return ""
		}
	}
	return ""
}

func hasAny(slice []string, targets ...string) bool {
	s := toSet(targets...)
	for _, x := range slice {
		if s[x] {
			return true
		}
	}
	return false
}

func sliceAfter(rest []string, token string) []string {
	if token == "" {
		return rest
	}
	for i, x := range rest {
		if x == token {
			return rest[i+1:]
		}
	}
	return rest
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type rawInstall struct {
	mgr    string
	action string
	spec   string
	scope  string
}

func findInstalls(prog string, subPtr *string, rest []string) []Install {
	sub := ""
	if subPtr != nil {
		sub = *subPtr
	}
	parts := strings.Split(sub, " ")
	s0 := parts[0]
	s1 := ""
	if len(parts) > 1 {
		s1 = parts[1]
	}
	a1 := sliceAfter(rest, s0)
	a2 := sliceAfter(a1, s1)

	var items []rawInstall
	addAll := func(mgr, action string, pkgs []string, scope string) {
		for _, p := range pkgs {
			items = append(items, rawInstall{mgr: mgr, action: action, spec: p, scope: scope})
		}
	}

	switch {
	case prog == "pip" && sub == "install":
		scope := ""
		if hasAny(rest, "--user") {
			scope = "user"
		}
		addAll("pip", "install", extractPkgs(a1, pipArgOpts, "-r", "--requirement", "-e", "--editable"), scope)
	case prog == "uv" && s0 == "pip" && s1 == "install":
		addAll("uv", "install", extractPkgs(a2, pipArgOpts, "-r", "--requirement", "-e", "--editable"), "")
	case prog == "uv" && sub == "add":
		addAll("uv", "install", extractPkgs(a1, pipArgOpts), "project")
	case prog == "uv" && s0 == "tool" && s1 == "install":
		addAll("uv", "install", extractPkgs(a2, pipArgOpts), "user")
	case prog == "uvx":
		if p, _ := firstArg(rest, toSet("--from", "--with", "-p", "--python")); p != "" {
			items = append(items, rawInstall{"uv", "run", p, ""})
		}
	case prog == "pipx" && (sub == "install" || sub == "inject"):
		addAll("pipx", "install", extractPkgs(a1, pipArgOpts), "user")
	case prog == "pipx" && sub == "run":
		if p, _ := firstArg(a1, toSet("--spec")); p != "" {
			items = append(items, rawInstall{"pipx", "run", p, ""})
		}
	case prog == "poetry" && sub == "add":
		addAll("poetry", "install", extractPkgs(a1, nil), "project")
	case (prog == "conda" || prog == "mamba") && sub == "install":
		addAll(prog, "install", extractPkgs(a1, toSet("-c", "--channel", "-n", "--name", "-p", "--prefix")), "")
	case prog == "yarn" && sub == "global add":
		addAll("yarn", "install", extractPkgs(a2, npmArgOpts), "global")
	case (prog == "npm" || prog == "pnpm" || prog == "yarn" || prog == "bun") &&
		(sub == "install" || sub == "i" || sub == "add" || sub == "ci"):
		scope := "project"
		if hasAny(rest, "-g", "--global") || (prog == "yarn" && hasAny(rest[:minInt(2, len(rest))], "global")) {
			scope = "global"
		}
		var pk []string
		for _, p := range extractPkgs(a1, npmArgOpts) {
			if p != "global" {
				pk = append(pk, p)
			}
		}
		if len(pk) == 0 {
			pk = []string{"(package.json 의존성)"}
		}
		addAll(prog, "install", pk, scope)
	case prog == "npx" || prog == "bunx" || (prog == "pnpm" && sub == "dlx"):
		target := rest
		if prog == "pnpm" {
			target = a1
		}
		if p, _ := firstArg(target, toSet("-p", "--package", "-c", "--call")); p != "" {
			mgr := "npx"
			if prog == "bunx" {
				mgr = "bun"
			}
			items = append(items, rawInstall{mgr, "run", p, ""})
		}
	case (prog == "apt" || prog == "apt-get" || prog == "dnf" || prog == "yum") && (sub == "install" || sub == "reinstall"):
		addAll(prog, "install", extractPkgs(a1, aptArgOpts), "system")
	case prog == "apk" && sub == "add":
		addAll("apk", "install", extractPkgs(a1, toSet("-X", "--repository", "-t", "--virtual")), "system")
	case prog == "snap" && sub == "install":
		addAll("snap", "install", extractPkgs(a1, toSet("--channel")), "system")
	case prog == "brew" && (sub == "install" || sub == "reinstall"):
		addAll("brew", "install", extractPkgs(a1, nil), "system")
	case prog == "cargo" && sub == "install":
		addAll("cargo", "install", extractPkgs(a1, toSet("--git", "--branch", "--tag", "--rev", "--root", "--version")), "user")
	case prog == "go" && (sub == "install" || sub == "get"):
		addAll("go", "install", extractPkgs(a1, nil), "user")
	case prog == "gem" && sub == "install":
		addAll("gem", "install", extractPkgs(a1, toSet("-v", "--version", "-i", "--install-dir")), "")
	case (prog == "docker" || prog == "podman") && sub == "pull":
		addAll(prog, "pull", extractPkgs(a1, toSet("--platform")), "")
	case ((prog == "docker" || prog == "podman") && sub == "compose pull") || (prog == "docker-compose" && sub == "pull"):
		mgr := prog
		if prog == "docker-compose" {
			mgr = "docker"
		}
		items = append(items, rawInstall{mgr, "pull", "(compose 이미지)", ""})
	case prog == "ollama" && sub == "pull":
		addAll("ollama", "pull", extractPkgs(a1, nil), "")
	case (prog == "hf" || prog == "huggingface-cli") && sub == "download":
		if p, _ := firstArg(a1, toSet("--repo-type", "--revision", "--local-dir", "--include", "--exclude", "--cache-dir", "--token")); p != "" {
			items = append(items, rawInstall{"huggingface", "download", p, ""})
		}
	case prog == "git" && sub == "clone":
		if p, _ := firstArg(a1, toSet("-b", "--branch", "--depth", "-o", "--origin", "--reference", "-c", "--config", "--filter", "-j", "--jobs")); p != "" {
			items = append(items, rawInstall{"git", "clone", p, ""})
		}
	case prog == "curl":
		hasOut := stdoutFile(rest) != ""
		for k, x := range rest {
			if x == "-O" || x == "--remote-name" || x == "--remote-name-all" || curlORe.MatchString(x) {
				hasOut = true
			} else if x == "-o" || x == "--output" || curlSmallOR.MatchString(x) {
				tgt := ""
				if k+1 < len(rest) {
					tgt = rest[k+1]
				}
				hasOut = hasOut || !nullTargets[tgt]
			} else if strings.HasPrefix(x, "--output=") {
				_, val, _ := strings.Cut(x, "=")
				hasOut = hasOut || !nullTargets[val]
			}
		}
		if hasOut {
			for _, u := range rest {
				if urlSchemeRe.MatchString(u) {
					items = append(items, rawInstall{"curl", "download", u, ""})
				}
			}
		}
	case prog == "wget":
		toNull := hasAny(rest, "--spider")
		for k, x := range rest {
			var m []string
			if m = wgetShortOR.FindStringSubmatch(x); m == nil {
				m = wgetLongOR.FindStringSubmatch(x)
			}
			if m != nil {
				tgt := m[1]
				if tgt == "" && k+1 < len(rest) {
					tgt = rest[k+1]
				}
				toNull = toNull || nullTargets[tgt]
			}
		}
		if !toNull {
			for _, u := range rest {
				if urlSchemeRe.MatchString(u) {
					items = append(items, rawInstall{"wget", "download", u, ""})
				}
			}
		}
	}

	out := make([]Install, 0, len(items))
	for _, it := range items {
		if it.spec == "" || it.spec == "&&" || it.spec == "||" {
			continue
		}
		var name string
		var ver *string
		if it.action == "download" || it.action == "clone" ||
			strings.HasPrefix(it.spec, "-r ") || strings.HasPrefix(it.spec, "--requirement ") ||
			strings.HasPrefix(it.spec, "-e ") || strings.HasPrefix(it.spec, "--editable ") {
			name = it.spec
		} else {
			name, ver = splitVer(it.mgr, it.spec)
		}
		out = append(out, Install{
			Manager: it.mgr,
			Action:  it.action,
			Package: clipRunes(name, 300),
			Version: ver,
			Scope:   strPtr(it.scope),
		})
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func analyzeRec(cmd string, res *[]Part, depth int) {
	for _, seg := range SplitSegments(cmd) {
		if len(*res) >= maxParts {
			return
		}
		flat, subs := SplitSubs(seg)
		prog, sub, rest, ok := parseSegment(flat)
		nested := make([]string, 0, len(subs)+1)
		nested = append(nested, subs...)
		if ok {
			*res = append(*res, Part{
				Program:    clipRunes(prog, 80),
				Subcommand: sub,
				Segment:    clipRunes(seg, 2000),
				Installs:   findInstalls(prog, sub, rest),
			})
			if inner := shellInline(prog, rest); inner != "" {
				nested = append([]string{inner}, nested...)
			}
		}
		if depth < maxDepth {
			for _, inner := range nested {
				analyzeRec(inner, res, depth+1)
			}
		}
	}
}

// Analyze decomposes a command string into sequential steps up to maxParts.
func Analyze(cmd string) []Part {
	res := make([]Part, 0)
	analyzeRec(cmd, &res, 0)
	if len(res) > maxParts {
		res = res[:maxParts]
	}
	for i := range res {
		res[i].Seq = i
	}
	return res
}

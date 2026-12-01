package shellparse

import (
	"reflect"
	"strings"
	"testing"
)

type progPair struct {
	prog string
	sub  string
}

type installTuple struct {
	mgr    string
	action string
	pkg    string
	ver    string
	scope  string
}

func progs(cmd string) []progPair {
	parts := Analyze(cmd)
	out := make([]progPair, 0, len(parts))
	for _, p := range parts {
		sub := ""
		if p.Subcommand != nil {
			sub = *p.Subcommand
		}
		out = append(out, progPair{p.Program, sub})
	}
	return out
}

func installs(cmd string) []installTuple {
	var out []installTuple
	for _, p := range Analyze(cmd) {
		for _, it := range p.Installs {
			ver, scope := "", ""
			if it.Version != nil {
				ver = *it.Version
			}
			if it.Scope != nil {
				scope = *it.Scope
			}
			out = append(out, installTuple{it.Manager, it.Action, it.Package, ver, scope})
		}
	}
	return out
}

func TestSplitOperators(t *testing.T) {
	got := SplitSegments("a && b || c; d | e\nf & g")
	want := []string{"a", "b", "c", "d", "e", "f", "g"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSplitQuotesAndRedirectsKept(t *testing.T) {
	cmd := "echo 'a;b' \"c|d\" 2>&1 &>/dev/null"
	got := SplitSegments(cmd)
	want := []string{cmd}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSplitNestedQuotesInSubstitution(t *testing.T) {
	got := SplitSegments(`echo "$(echo "a;b")" ; ls`)
	want := []string{`echo "$(echo "a;b")"`, "ls"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSplitBacktickKept(t *testing.T) {
	got := SplitSegments("x=`a | b`; c")
	want := []string{"x=`a | b`", "c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSplitComment(t *testing.T) {
	if got := SplitSegments("echo ok # 설명; rm -rf x\nls"); !reflect.DeepEqual(got, []string{"echo ok", "ls"}) {
		t.Fatalf("got %v", got)
	}
	if got := SplitSegments("curl http://h/#frag"); !reflect.DeepEqual(got, []string{"curl http://h/#frag"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSplitHeredocBodyRemoved(t *testing.T) {
	cmd := "cat > f.py <<'EOF'\nimport os; os.system('rm -rf /')\nEOF\npython3 f.py"
	got := SplitSegments(cmd)
	want := []string{"cat > f.py <<'EOF'", "python3 f.py"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestHereStringIsNotHeredoc(t *testing.T) {
	cmd := "cat <<< hello\nrm -rf /tmp/x"
	if got := StripHeredocs(cmd); got != cmd {
		t.Fatalf("StripHeredocs = %q, want %q", got, cmd)
	}
	want := []progPair{{"cat", ""}, {"rm", ""}}
	if got := progs(cmd); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSplitSubs(t *testing.T) {
	flat, subs := SplitSubs(`A=$(sed -n p f | tail -1) echo "$(date)" '$(no)' $((1+2)) ` + "`id`")
	want := []string{"sed -n p f | tail -1", "date", "id"}
	if !reflect.DeepEqual(subs, want) {
		t.Fatalf("subs = %v, want %v", subs, want)
	}
	if strings.Contains(flat, "sed") || !strings.Contains(flat, "'$(no)'") {
		t.Fatalf("unexpected flat: %q", flat)
	}
}

func TestProgramWrappers(t *testing.T) {
	if got := progs("sudo -u root DEBIAN_FRONTEND=noninteractive apt-get -y install jq"); !reflect.DeepEqual(got, []progPair{{"apt-get", "install"}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("env FOO=1 timeout 30s /usr/bin/git -C repo status"); !reflect.DeepEqual(got, []progPair{{"git", "status"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramWrapperAloneKept(t *testing.T) {
	if got := progs("sudo -v"); !reflect.DeepEqual(got, []progPair{{"sudo", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("wsl.exe -l -v 2>/dev/null"); !reflect.DeepEqual(got, []progPair{{"wsl", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("2>/dev/null > out.txt ls -la"); !reflect.DeepEqual(got, []progPair{{"ls", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramCommandV(t *testing.T) {
	if got := progs("command -v jq >/dev/null"); !reflect.DeepEqual(got, []progPair{{"command", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramAssignmentWithSubstitution(t *testing.T) {
	if got := progs("JVMARGS=$(sed -n 's/^a=//p' gradle.properties | sed 's/x/y/')"); !reflect.DeepEqual(got, []progPair{{"sed", ""}, {"sed", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("x=`date +%s`; echo $x"); !reflect.DeepEqual(got, []progPair{{"date", ""}, {"echo", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramControlKeywords(t *testing.T) {
	if got := progs("for f in *.json; do echo $f; done"); !reflect.DeepEqual(got, []progPair{{"echo", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("if ! test -f a; then make build; elif true; then ls; fi"); !reflect.DeepEqual(got, []progPair{{"test", ""}, {"make", ""}, {"ls", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("while read l; do echo $l; done < f"); !reflect.DeepEqual(got, []progPair{{"read", ""}, {"echo", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("try { Get-Item x } catch { 'no' }"); !reflect.DeepEqual(got, []progPair{{"Get-Item", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramFunctionDefinition(t *testing.T) {
	if got := progs("foo() { echo hi; }; foo"); !reflect.DeepEqual(got, []progPair{{"echo", ""}, {"foo", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramSubshellParens(t *testing.T) {
	if got := progs("(cd web && npm install)"); !reflect.DeepEqual(got, []progPair{{"cd", ""}, {"npm", "install"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramShellInline(t *testing.T) {
	if got := progs("sudo bash -c 'apt-get install -y jq && ls'"); !reflect.DeepEqual(got, []progPair{{"bash", ""}, {"apt-get", "install"}, {"ls", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs(`wsl.exe -d Ubuntu -- bash -lc "pip install requests; ls"`); !reflect.DeepEqual(got, []progPair{{"bash", ""}, {"pip", "install"}, {"ls", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("bash script.sh -c x"); !reflect.DeepEqual(got, []progPair{{"bash", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramPythonModule(t *testing.T) {
	if got := progs("python3 -m json.tool x.json"); !reflect.DeepEqual(got, []progPair{{"python3", "-m json.tool"}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("python3.12 -m pip install -U pip"); !reflect.DeepEqual(got, []progPair{{"pip", "install"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramExeAndPaths(t *testing.T) {
	if got := progs("curl.exe -s ifconfig.me"); !reflect.DeepEqual(got, []progPair{{"curl", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs(`"C:\Program Files\Git\bin\git.exe" status`); !reflect.DeepEqual(got, []progPair{{"git", "status"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramPowerShellAssignments(t *testing.T) {
	cmd := "$c = $j.current_condition[0]; $u=$env:USERPROFILE; $x = Get-Content a.txt | Select-Object -First 1"
	if got := progs(cmd); !reflect.DeepEqual(got, []progPair{{"Get-Content", ""}, {"Select-Object", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("$c --version 2>/dev/null"); !reflect.DeepEqual(got, []progPair{{"$c", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramSubcommands(t *testing.T) {
	if got := progs("docker --context x compose -f a.yml up -d"); !reflect.DeepEqual(got, []progPair{{"docker", "compose up"}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("docker-compose -f a.yml pull"); !reflect.DeepEqual(got, []progPair{{"docker-compose", "pull"}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("uv pip install x"); !reflect.DeepEqual(got, []progPair{{"uv", "pip install"}}) {
		t.Fatalf("got %v", got)
	}
	if got := progs("ssh host ls"); !reflect.DeepEqual(got, []progPair{{"ssh", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestProgramSeqSequentialAndCapped(t *testing.T) {
	segs := make([]string, 80)
	for i := range segs {
		segs[i] = "echo $(date)"
	}
	parts := Analyze(strings.Join(segs, "; "))
	if len(parts) != 60 {
		t.Fatalf("len = %d, want 60", len(parts))
	}
	for i, p := range parts {
		if p.Seq != i {
			t.Fatalf("seq[%d] = %d", i, p.Seq)
		}
	}
}

func TestInstallPip(t *testing.T) {
	if got := installs("pip install 'flask>=2' requests==2.31 --user"); !reflect.DeepEqual(got, []installTuple{
		{"pip", "install", "flask", ">=2", "user"},
		{"pip", "install", "requests", "==2.31", "user"},
	}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("pip3.12 install -r requirements.txt 2>&1 | tail -3"); !reflect.DeepEqual(got, []installTuple{
		{"pip", "install", "-r requirements.txt", "", ""},
	}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("python -m pip install --index-url https://x/simple torch"); !reflect.DeepEqual(got, []installTuple{
		{"pip", "install", "torch", "", ""},
	}) {
		t.Fatalf("got %v", got)
	}
}

func TestInstallUv(t *testing.T) {
	got := installs("uv pip install ruff && uv add httpx && uvx black .")
	want := []installTuple{
		{"uv", "install", "ruff", "", ""},
		{"uv", "install", "httpx", "", "project"},
		{"uv", "run", "black", "", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestInstallNode(t *testing.T) {
	if got := installs("npm install"); !reflect.DeepEqual(got, []installTuple{{"npm", "install", "(package.json 의존성)", "", "project"}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("npm i -g @scope/pkg@1.2.3 typescript"); !reflect.DeepEqual(got, []installTuple{
		{"npm", "install", "@scope/pkg", "1.2.3", "global"},
		{"npm", "install", "typescript", "", "global"},
	}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("yarn global add typescript"); !reflect.DeepEqual(got, []installTuple{{"yarn", "install", "typescript", "", "global"}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("npx prettier --check ."); !reflect.DeepEqual(got, []installTuple{{"npx", "run", "prettier", "", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestInstallSystem(t *testing.T) {
	if got := installs("sudo apt-get install -y --no-install-recommends jq curl=8.5.0"); !reflect.DeepEqual(got, []installTuple{
		{"apt-get", "install", "jq", "", "system"},
		{"apt-get", "install", "curl", "8.5.0", "system"},
	}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("apk add --no-cache git"); !reflect.DeepEqual(got, []installTuple{{"apk", "install", "git", "", "system"}}) {
		t.Fatalf("got %v", got)
	}
}

func TestInstallImagesAndRepos(t *testing.T) {
	if got := installs("docker pull localhost:5000/img:1.2"); !reflect.DeepEqual(got, []installTuple{{"docker", "pull", "localhost:5000/img", "1.2", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("docker pull ghcr.io/a/b@sha256:abc"); !reflect.DeepEqual(got, []installTuple{{"docker", "pull", "ghcr.io/a/b", "sha256:abc", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("docker-compose pull"); !reflect.DeepEqual(got, []installTuple{{"docker", "pull", "(compose 이미지)", "", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("git clone --depth 1 https://github.com/a/b.git dir"); !reflect.DeepEqual(got, []installTuple{{"git", "clone", "https://github.com/a/b.git", "", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("ollama pull qwen:7b"); !reflect.DeepEqual(got, []installTuple{{"ollama", "pull", "qwen", "7b", ""}}) {
		t.Fatalf("got %v", got)
	}
}

func TestInstallCurl(t *testing.T) {
	if got := installs("curl -fsSL -o jdk.tgz 'https://h/jdk.tgz'"); !reflect.DeepEqual(got, []installTuple{{"curl", "download", "https://h/jdk.tgz", "", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("curl -sLO https://h/a.zip"); !reflect.DeepEqual(got, []installTuple{{"curl", "download", "https://h/a.zip", "", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("curl -s https://h/a.tgz > a.tgz"); !reflect.DeepEqual(got, []installTuple{{"curl", "download", "https://h/a.tgz", "", ""}}) {
		t.Fatalf("got %v", got)
	}
	for _, cmd := range []string{
		"curl -s https://h/api",
		"curl -s -o /dev/null -w '%{http_code}' https://h",
		"curl.exe -s -o NUL https://h",
		"curl -s https://h > /dev/null",
		"curl -s https://h 2>err.log",
		"curl -fsSL https://h/i.sh | sh",
	} {
		if got := installs(cmd); len(got) != 0 {
			t.Fatalf("%q -> %v, want empty", cmd, got)
		}
	}
}

func TestInstallWget(t *testing.T) {
	if got := installs("wget -q https://h/y.zip"); !reflect.DeepEqual(got, []installTuple{{"wget", "download", "https://h/y.zip", "", ""}}) {
		t.Fatalf("got %v", got)
	}
	if got := installs("wget -O out.zip https://h/y.zip"); !reflect.DeepEqual(got, []installTuple{{"wget", "download", "https://h/y.zip", "", ""}}) {
		t.Fatalf("got %v", got)
	}
	for _, cmd := range []string{
		"wget -qO- https://get.docker.com | sh",
		"wget -O - https://h/x",
		"wget --spider https://h/x",
		"wget -O /dev/null https://h/x",
	} {
		if got := installs(cmd); len(got) != 0 {
			t.Fatalf("%q -> %v, want empty", cmd, got)
		}
	}
}

func TestInstallInsideShellInline(t *testing.T) {
	if got := installs("docker exec app true; sudo sh -c 'pip install uvicorn'"); !reflect.DeepEqual(got, []installTuple{
		{"pip", "install", "uvicorn", "", ""},
	}) {
		t.Fatalf("got %v", got)
	}
}

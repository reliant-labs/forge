package codemod

import (
	"regexp"
	"strings"

	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_testcache.go — let `task test` and `task test:integration`
// replay Go's cached results, in a Taskfile whose test lanes forge's
// tests-capture shape wrote.

func init() {
	registerTemplateFix(templateFix{
		name:    "taskfile-cacheable-test-lanes",
		version: "v1.34.0",
		short:   "Drop -count=1 from task test and test:integration, so unchanged packages replay Go's cached results",
		long: `Let the scaffolded test and test:integration lanes replay Go's test cache.

Both lanes ran 'go test -count=1', so every run re-ran every package, changed
or not. A replay is sound once a test's result depends only on what Go's test
cache keys it on (its binary, its flags, and the files and env vars the test
process reads): since v1.34.0 testkit.Inputs and testkit.DeclareInputs open the
files a test's child processes read, testkit.Uncached opts a test out (it reads
FORGE_TEST_NONCE, which forge test capture sets afresh per run), forge lint
--slow-tests reports a test that execs a child with none of them
(forge-test-cache-unsound), and forge.yaml's ci.test.uncached runs the packages
not yet clean with -count=1.

This removes -count=1 from the 'go test' of every 'forge test capture' line
recording lane unit or integration (test:e2e, which reads a running stack,
keeps it), and adds the template's explanation under the unit lane's coverage
comment. A lane already without -count=1 is left alone.`,
		candidates: globCandidates("Taskfile.yml"),
		ready:      templateContains(templates.ProjectTemplates(), "Taskfile.yml.tmpl", "testkit.DeclareInputs"),
		tier2:      true,
		rewrite:    rewriteTaskfileCacheableTestLanes,
	})
}

// taskfileCachedLane matches a capture line recording the unit or
// integration lane (not a project's own integration-* lane).
var taskfileCachedLane = regexp.MustCompile(`test capture .*--lane (unit|integration)[ {'"]`)

// taskfileCacheAnchor is the last line of the unit lane's coverage comment,
// which the explanation follows.
const taskfileCacheAnchor = "      # results are recorded on every run; test:integration does the same.\n"

// taskfileCacheComment is the template's explanation of the missing -count=1.
const taskfileCacheComment = "      #\n" +
	"      # No -count=1, here or in test:integration: Go replays a package's cached\n" +
	"      # pass only while its test binary, its flags and every file and env var\n" +
	"      # its tests read are unchanged, so a replay is a real pass. A test whose\n" +
	"      # child process reads module files declares them (testkit.Inputs,\n" +
	"      # testkit.DeclareInputs), one that depends on outside state (a running\n" +
	"      # service) calls testkit.Uncached, and `forge lint --slow-tests` names a\n" +
	"      # test that execs a child with neither (forge-test-cache-unsound). Until\n" +
	"      # a package is clean, list it in forge.yaml's ci.test.uncached.\n"

func rewriteTaskfileCacheableTestLanes(_ string, src []byte) (out []byte, note, next string) {
	lines := strings.SplitAfter(string(src), "\n")
	changed := false
	for i, l := range lines {
		if !taskfileCachedLane.MatchString(l) {
			continue
		}
		if j := strings.Index(l, " go test "); j >= 0 && strings.Contains(l[j:], " -count=1") {
			lines[i] = l[:j] + strings.Replace(l[j:], " -count=1", "", 1)
			changed = true
		}
	}
	if !changed {
		return nil, "", ""
	}
	s := strings.Join(lines, "")
	if !strings.Contains(s, taskfileCacheComment) {
		s = strings.Replace(s, taskfileCacheAnchor, taskfileCacheAnchor+taskfileCacheComment, 1)
	}
	return []byte(s), "task test and test:integration replay Go's cached results (no -count=1); see ci.test.uncached for a package that must not", ""
}

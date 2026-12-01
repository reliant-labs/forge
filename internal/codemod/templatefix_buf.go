package codemod

import (
	"regexp"
	"strings"

	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_buf.go — the template fixes to the Tier-2 buf.yaml.

func init() {
	registerTemplateFix(templateFix{
		name:    "buf-breaking-idempotency",
		version: "v1.19.0",
		short:   "Let buf breaking accept the NO_SIDE_EFFECTS option forge lint asks every read rpc to declare",
		long: `Except RPC_SAME_IDEMPOTENCY_LEVEL from buf.yaml's breaking rules.

forge lint (forge-idempotency-read-undeclared) asks every read rpc to declare
'option idempotency_level = NO_SIDE_EFFECTS;'. On an rpc that already shipped,
buf breaking then reports RPC_SAME_IDEMPOTENCY_LEVEL, so the scaffolded
proto-breaking check failed the change forge itself asked for. Adding the
option breaks no client (older clients keep POSTing; the server accepts a GET
as well); buf cannot tell that from the breaking direction, dropping it from
a read, which the same lint fails. Since v1.19.0 the scaffolded buf.yaml
excepts the rule, with that reason.

This adds the except block, with its comment, to the end of buf.yaml's
breaking: section. A buf.yaml that already names the rule (in except, ignore
or ignore_only) is left alone; one whose breaking: section already has an
except: list, or that has no breaking: section at the scaffold's indent, is
listed with the line to add.`,
		candidates: globCandidates("buf.yaml"),
		ready:      templateContains(templates.ProjectTemplates(), "buf.yaml.tmpl", bufIdempotencyRule),
		tier2:      true,
		rewrite:    rewriteBufBreakingIdempotency,
	})
}

// bufIdempotencyRule is the buf breaking rule the fix excepts.
const bufIdempotencyRule = "RPC_SAME_IDEMPOTENCY_LEVEL"

// bufBreakingIdempotencyExcept is what buf.yaml.tmpl ends its breaking:
// section with.
const bufBreakingIdempotencyExcept = "  # Adding `option idempotency_level = NO_SIDE_EFFECTS;` to a read rpc, as\n" +
	"  # `forge lint` asks of every read (forge-idempotency-read-undeclared),\n" +
	"  # breaks no client: older clients keep POSTing it, and the server accepts a\n" +
	"  # GET as well. buf cannot tell that direction from the breaking one\n" +
	"  # (dropping the option from a read, which the same lint fails), so its rule\n" +
	"  # is off here and forge lint guards reads instead.\n" +
	"  except:\n" +
	"    - " + bufIdempotencyRule + "\n"

var (
	bufTopLevelKey   = regexp.MustCompile(`^[^\s#]`)
	bufBreakingUse   = regexp.MustCompile(`(?m)^  use:\s*$`)
	bufBreakingExcpt = regexp.MustCompile(`(?m)^  except:`)
)

func rewriteBufBreakingIdempotency(_ string, src []byte) (out []byte, note, next string) {
	s := string(src)
	if strings.Contains(s, bufIdempotencyRule) {
		return nil, "", ""
	}
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	lines := strings.SplitAfter(s, "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimRight(l, " \r\n") == "breaking:" {
			start = i
			break
		}
	}
	const add = "add `except: [" + bufIdempotencyRule + "]` under buf.yaml's breaking: (forge lint asks every read rpc to declare NO_SIDE_EFFECTS, which buf breaking otherwise reports)"
	if start < 0 {
		// No breaking: section — buf's defaults (FILE) apply, and so does the rule.
		return nil, "", add
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if bufTopLevelKey.MatchString(lines[i]) {
			end = i
			break
		}
	}
	block := strings.Join(lines[start+1:end], "")
	if !bufBreakingUse.MatchString(block) || bufBreakingExcpt.MatchString(block) {
		return nil, "", add
	}
	// After the section's last non-blank line, so trailing blank lines stay
	// between it and the next key.
	at := end
	for at > start+1 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	head := strings.Join(lines[:at], "")
	tail := strings.Join(lines[at:], "")
	return []byte(head + bufBreakingIdempotencyExcept + tail),
		"buf breaking no longer reports the NO_SIDE_EFFECTS option forge lint asks reads to declare (" + bufIdempotencyRule + " excepted)", ""
}
